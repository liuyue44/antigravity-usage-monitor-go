package bridge

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/lease"
	"usage-monitor/internal/ls"
	"usage-monitor/internal/nodefallback"
	"usage-monitor/internal/settings"
	"usage-monitor/internal/telemetry"
	"usage-monitor/internal/web"
)

type Controller struct {
	service *web.Service
	role string
	wake chan struct{}
	mu sync.RWMutex
	renderers []target
	remotes map[string]*remoteHost
}

func New(s *web.Service,role string) *Controller {
	b:=&Controller{service:s,role:role,wake:make(chan struct{},1)}
	s.Changed=b.Notify
	s.RemoteTelemetry=b.remoteSnapshot
	s.Telemetry.LS.SetFallback(b.rpc)
	return b
}

func (b *Controller) Notify() {select {case b.wake<-struct{}{}:default:}}

func (b *Controller) rpc(ctx context.Context,method string,data jsonx.Object) (jsonx.Object,error) {
	b.mu.RLock()
	targets:=b.renderers
	b.mu.RUnlock()
	for _,t:=range targets {
		var out jsonx.Object
		if err:=eval(ctx,t,rendererRPC(method,data),true,&out);err==nil && out!=nil {return out,nil}
		if ctx.Err()!=nil {return nil,ctx.Err()}
	}
	return nil,ls.ErrOffline
}

func (b *Controller) Run(ctx context.Context) {
	p:=b.service.Paths
	file:=p.File(lease.File)
	// The directory watch is armed before reading the lease so a release
	// between the read and the wait cannot be missed.
	if err:=os.MkdirAll(filepath.Dir(file),0700);err!=nil {fmt.Fprintln(os.Stderr,"usage-monitor bridge:",err);return}
	watch,err:=lease.Watch(filepath.Dir(file))
	if err!=nil {fmt.Fprintln(os.Stderr,"usage-monitor lease watch:",err);return}
	defer watch.Close()
	owner:=lease.Owner{Path:file,Role:b.role,Version:p.BundleVersion()}
	for ctx.Err()==nil {
		cur:=lease.Read(file)
		now:=time.Now()
		if b.role!="sidecar" {
			if deadline:=lease.SidecarDeadline(cur,now);!deadline.IsZero() {
				if watch.Wait(ctx,deadline)!=nil {return}
				continue
			}
		}
		desired:=lease.State{SyncState:"pending"}
		owned,err:=owner.Claim(desired,now)
		if err!=nil {fmt.Fprintln(os.Stderr,"usage-monitor bridge lease:",err)}
		if !owned || err!=nil {
			delay:=2*time.Second
			if b.role!="sidecar" && cur.Updated>0 {
				delay=max(time.Second,time.Until(time.UnixMilli(cur.Updated).Add(lease.TTL)))
			}
			if watch.Wait(ctx,time.Now().Add(delay))!=nil {return}
			continue
		}
		err=b.runOwned(ctx,&owner,desired)
		if releaseErr:=owner.Release();releaseErr!=nil {
			fmt.Fprintln(os.Stderr,"usage-monitor release bridge:",releaseErr)
		}
		if err!=nil && ctx.Err()==nil {
			fmt.Fprintln(os.Stderr,"usage-monitor bridge:",err)
			if watch.Wait(ctx,time.Now().Add(2*time.Second))!=nil {return}
		}
	}
}

type negative struct { port int; stamp int64; until time.Time }
type runtimeBridge struct {
	port int
	token string
	known map[string]target
	failed map[string]negative
	files []string
	rpcMode bool
	theme jsonx.Object
	contextSig string
	contextApplied map[string]bool
	stand *web.Server
	standPort int
	lastWarm time.Time
	hostI18n hostTranslations
	remotes map[string]*remoteHost
	vsCode vsCodeSupport
	authorities map[string]remoteAuthority
	nextVsCodeProvision time.Time
}

func (b *Controller) runOwned(ctx context.Context,owner *lease.Owner,state lease.State) error {
	ctx,stop:=context.WithCancel(ctx)
	defer stop()
	var secret [32]byte
	if _,err:=rand.Read(secret[:]);err!=nil {return err}
	rt:=runtimeBridge{token:hex.EncodeToString(secret[:]),known:make(map[string]target),failed:make(map[string]negative),
		files:debuggerFiles(b.service.Paths),contextApplied:make(map[string]bool)}
	server,err:=web.Listen("127.0.0.1",0,b.service.Handler(web.Bridge,rt.token))
	if err!=nil {return err}
	defer server.Stop()
	rt.port=server.Addr.(*net.TCPAddr).Port
	state.BridgePort,state.BridgeToken=rt.port,rt.token
	defer func(){
		stop()
		if rt.stand!=nil {rt.stand.Stop()}
		if !lease.HasFreshSidecarLeaseOther(lease.Read(owner.Path),time.Now(),os.Getpid()) {
			rt.dispose()
			disposeCtx,cancel:=context.WithTimeout(context.Background(),1500*time.Millisecond)
			rt.hostI18n.clear(disposeCtx)
			cancel()
		}
		b.mu.Lock();b.renderers,b.remotes=nil,nil;b.mu.Unlock()
		for _,r:=range rt.remotes {r.close()}
	}()
	lastVersion:=time.Time{}
	for ctx.Err()==nil {
		now:=time.Now()
		if b.role!="sidecar" && lease.HasFreshSidecarLease(lease.Read(owner.Path),now) {return nil}
		if now.Sub(lastVersion)>time.Minute {
			owner.Version=b.service.Paths.BundleVersion()
			lastVersion=now
		}
		ok,err:=owner.Claim(state,now)
		if err!=nil || !ok {return err}
		cfg:=b.service.Settings.Get()
		b.configureStandalone(&rt,cfg)
		pollCtx,cancel:=context.WithTimeout(ctx,11*time.Second)
		b.poll(pollCtx,ctx,&rt,cfg,owner.Version,&state)
		cancel()
		if ctx.Err()!=nil {return nil}
		ok,err=owner.Claim(state,time.Now())
		if err!=nil || !ok {return err}
		next:=12*time.Second
		if rt.rpcMode {next=600*time.Millisecond}
		timer:=time.NewTimer(next)
		select {
		case <-ctx.Done():timer.Stop();return nil
		case <-b.wake:timer.Stop()
		case <-timer.C:
		}
	}
	return nil
}

func (b *Controller) configureStandalone(rt *runtimeBridge,cfg settings.Values) {
	port:=int(jsonx.Int(cfg["standalonePort"]))
	if env:=strings.TrimSpace(os.Getenv("USAGE_MONITOR_STANDALONE_PORT"));env!="" {
		if n,err:=strconv.Atoi(env);err==nil && n>=1024 && n<=65535 {port=n}
	}
	if port==rt.standPort {return}
	if rt.stand!=nil {rt.stand.Stop();rt.stand=nil}
	rt.standPort=port
	if port==0 {return}
	host:=jsonx.First(strings.TrimSpace(os.Getenv("USAGE_MONITOR_STANDALONE_HOST")),"127.0.0.1")
	token:=strings.TrimSpace(os.Getenv("USAGE_MONITOR_STANDALONE_TOKEN"))
	if !web.Loopback(host) && token=="" {fmt.Fprintln(os.Stderr,"usage-monitor: standalone token required for non-loopback host");return}
	s,err:=web.Listen(host,port,b.service.Handler(web.Standalone,token))
	if err!=nil {
		fmt.Fprintln(os.Stderr,"usage-monitor standalone:",err)
		return
	}
	rt.stand=s
}

func (rt *runtimeBridge) discover(ctx context.Context) (all []target,foundFile,stale bool) {
	ports:=make(map[int]bool)
	now:=time.Now()
	for _,f:=range rt.files {
		info,err:=os.Stat(f)
		if err!=nil {delete(rt.failed,f);continue}
		foundFile=true
		stamp:=info.ModTime().UnixNano()
		if x,ok:=rt.failed[f];ok && x.stamp==stamp && now.Before(x.until) {stale=true;continue}
		file,err:=os.Open(f);if err!=nil {continue}
		b,_:=io.ReadAll(io.LimitReader(file,256));file.Close()
		line,_,_:=strings.Cut(string(b),"\n")
		port,err:=strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line,"\ufeff")))
		if err!=nil || port<=0 || port>65535 {continue}
		if ports[port] {continue};ports[port]=true
		pages,err:=targetsAt(ctx,port)
		if err!=nil {
			stale=true
			rt.failed[f]=negative{port,stamp,now.Add(24*time.Second)}
			continue
		}
		delete(rt.failed,f)
		all=append(all,pages...)
	}
	return
}

func (b *Controller) poll(ctx,ownerCtx context.Context,rt *runtimeBridge,cfg settings.Values,version string,state *lease.State) {
	targets,found,stale:=rt.discover(ctx)
	enabled:=cfg["enableWindowOverlay"]!=false
	state.HostI18nAppliedCount=rt.hostI18n.sync(ctx,b.service.Paths,rt.token,targets,enabled)
	rt.vsCode.refresh(b.service.Paths)
	if cfg["autoConfigureLaunch"]!=false && rt.vsCode.installed && (rt.vsCode.stable || rt.vsCode.insiders || rt.vsCode.portable || rt.vsCode.cli) &&
		time.Now().After(rt.nextVsCodeProvision) && b.service.Telemetry.LS.Address()!="test.invalid" {
		rt.nextVsCodeProvision=time.Now().Add(15*time.Minute)
		go func(){_,_ = nodefallback.Internal(ownerCtx,b.service.Paths,"vscode-provision",jsonx.Object{"enableRemoteSsh":cfg["enableRemoteSshTelemetry"]})}()
	}
	targets=b.remoteTargets(ctx,ownerCtx,rt,targets,cfg)
	eligible:=make([]target,0,len(targets))
	renderers:=make([]target,0,4)
	for _,t:=range targets {
		if t.swarm {continue}
		if !t.ide && t.endpointID=="" && len(renderers)<4 {renderers=append(renderers,t)}
		if !enabled && !t.vsCode {continue}
		if t.vsCode && !t.frame && t.endpointID=="" && !rt.vsCode.hasExtension(t) {
			hasChat:=false
			for _,f:=range targets {
				if f.frame && f.port==t.port && f.workbenchID==t.ID {hasChat=true;break}
			}
			if !hasChat {
				if !rt.vsCode.cli {continue}
				t.forceTopbar=true
			}
		}
		eligible=append(eligible,t)
	}
	b.mu.Lock();b.renderers=renderers;b.mu.Unlock()
	targets=eligible
	state.Targets,state.AliveCount=len(eligible),0
	if len(targets)==0 {
		rt.dispose()
		clear(rt.known)
		rt.rpcMode=false
		switch {
		case !enabled:state.SyncState="disabled"
		case stale:state.SyncState="stale-port"
		case found:state.SyncState="waiting-window"
		default:state.SyncState="port-missing"
		}
		b.warmCLI(ctx,rt)
		return
	}
	state.SyncState="pending"
	panel:=b.service.Paths.Panel
	app,err:=b.service.Assets.Read(filepath.Join(panel,"app.js"));if err!=nil {return}
	css,err:=b.service.Assets.Read(filepath.Join(panel,"styles.css"));if err!=nil {return}
	prefs:=jsonx.Obj(cfg["modelContextWindows"])
	if cfg["riskyFeaturesEnabled"]!=true || cfg["contextWindowRiskAccepted"]!=true || cfg["contextWindowMainEnabled"]==false {prefs=nil}
	contextSig:=version+"|"+js(prefs)
	if rt.contextSig!=contextSig {clear(rt.contextApplied);rt.contextSig=contextSig}
	platform:=runtime.GOOS;if platform=="windows" {platform="win32"}
	probedTheme:=false
	next:=make(map[string]target,len(targets))
	cdpTransport:=false
	for _,t:=range targets {
		if ctx.Err()!=nil {
			// Keep the remaining live windows available for later disposal.
			for k,t:=range rt.known {if _,ok:=next[k];!ok {next[k]=t}}
			break
		}
		known,ok:=rt.known[t.WS]
		mount:=jsonx.First(cfg["windowMountMode"],"dual")
		if t.vsCode {mount=jsonx.First(cfg["vsCodeMountMode"],"composer")}
		if t.forceTopbar {mount="dual"}
		endpoint:=jsonx.First(t.endpointID,"local")
		conf:=jsonx.Object{"port":rt.port,"token":rt.token,"bundleVersion":version,"mountMode":mount,"hostRouteCascadeId":t.route,
			"isIdeChatFrame":t.frame,"isVsCodeHost":t.vsCode,"forceTopbarMode":t.forceTopbar,
			"endpointId":endpoint,"isRemoteEndpoint":t.endpointID!="","endpointLabel":t.endpointLabel}
		route:=t.route
		if t.ide && route=="" && (!ok || known.route!="") {
			_ = eval(ctx,t,domRoute,false,&route)
		}
		conf["hostRouteCascadeId"]=route
		probe:=`(() => {
const o=window.__AGUsageMonitorOverlay,b=window.__AGUsageMonitorBridge;
return {alive:!!o?.ensureAlive?.(false),version:String(o?.bundleVersion || ''),port:Number(b?.port || 0),
route:String(b?.hostRouteCascadeId || ''),mode:String(o?.getMountMode?.() || ''),
endpoint:String(b?.endpointId || 'local'),forceTopbar:!!b?.forceTopbarMode,vsCode:!!b?.isVsCodeHost,
transport:String(b?.transportMode || 'http'),own:b?.token===`+js(rt.token)+`,
batch:b?.token===`+js(rt.token)+` && Array.isArray(b?.rpcQueue) && b.rpcQueue.length ? b.rpcQueue.splice(0,8) : []};
})()`
		var snap struct {
			Alive,Own,ForceTopbar,VsCode bool
			Version,Route,Mode,Transport,Endpoint string
			Port int
			Batch []jsonx.Object
		}
		if err:=eval(ctx,t,probe,false,&snap);err!=nil {continue}
		if !probedTheme && !t.frame && (rt.theme==nil || !rt.rpcMode) {
			var theme jsonx.Object
			if eval(ctx,t,themeExpression(),false,&theme)==nil && theme!=nil {
				rt.theme,_=settings.SaveTheme(b.service.Paths.File(settings.HostTheme),theme,"cdp")
				probedTheme=true
			}
		}
		if snap.Alive && snap.Version==version {
			if !snap.Own || snap.Port!=rt.port || snap.Route!=route || snap.Mode!=mount || snap.Endpoint!=endpoint || snap.VsCode!=t.vsCode || snap.ForceTopbar!=t.forceTopbar {
				expr:=`(() => {
const o=window.__AGUsageMonitorOverlay;
o.updateBridge?.(`+js(conf)+`);o.applyMountMode?.(`+js(mount)+`);o.syncHostRoute?.();return !!o.ensureAlive?.(false);
})()`
				if err:=eval(ctx,t,expr,false,&snap.Alive);err!=nil {continue}
			}
		} else {
			conf["platform"],conf["stylesCss"]=platform,string(css)
			expr:=`window.__AGUsageMonitorOverlay?.dispose?.();
window.__AGUsageMonitorBridge=`+js(conf)+";\n"+string(app)+"\n;Boolean(window.__AGUsageMonitorOverlay?.ensureAlive?.());"
			if err:=eval(ctx,t,expr,false,&snap.Alive);err!=nil {continue}
		}
		if !snap.Alive {delete(rt.contextApplied,t.WS);continue}
		if !rt.contextApplied[t.WS] && !t.ide && t.endpointID=="" {
			rt.contextApplied[t.WS]=b.applyContextPrefs(ctx,t,rt.token,prefs)
		}
		t.route=route;next[t.WS]=t
		state.AliveCount++
		if snap.Transport=="cdp" || len(snap.Batch)>0 {cdpTransport=true}
		if len(snap.Batch)>0 {
			// A management request may take much longer than a CDP poll. Its
			// lifetime belongs to the bridge, not to the polling tick.
			t,batch:=t,snap.Batch
			go func(){
				ctx,cancel:=context.WithTimeout(ownerCtx,125*time.Second);defer cancel()
				out:=b.relay(ctx,rt,endpoint,batch)
				_ = eval(ctx,t,"window.__AGUsageMonitorOverlay?.deliverRpc?.("+js(out)+");",false,nil)
			}()
		}
	}
	for k,t:=range rt.known {
		if _,ok:=next[k]; !ok {rt.disposeTarget(ctx,t)}
	}
	for k:=range rt.contextApplied {if _,ok:=next[k];!ok {delete(rt.contextApplied,k)}}
	rt.known=next
	rt.rpcMode=cdpTransport
	if state.AliveCount>0 {state.SyncState="active"}
	state.HostTheme=rt.theme
}

func (b *Controller) warmCLI(ctx context.Context,rt *runtimeBridge) {
	if b.role=="sidecar" || time.Since(rt.lastWarm)<12*time.Second {return}
	found:=false
	for _,dir:=range b.service.Paths.Daemons {
		entries,_:=os.ReadDir(dir)
		for _,e:=range entries {if !e.IsDir() && strings.HasPrefix(e.Name(),"hub_") && strings.HasSuffix(e.Name(),".json") {found=true;break}}
		if found {break}
	}
	if !found {return}
	rt.lastWarm=time.Now()
	ctx,cancel:=context.WithTimeout(ctx,5*time.Second);defer cancel()
	_,_ = b.service.Telemetry.Snapshot(ctx,telemetry.Options{Scope:"capsule"})
}

func (rt *runtimeBridge) dispose() {
	if len(rt.known)==0 {return}
	ctx,cancel:=context.WithTimeout(context.Background(),1400*time.Millisecond);defer cancel()
	var all sync.WaitGroup
	for _,t:=range rt.known {
		all.Add(1)
		go func(){defer all.Done();rt.disposeTarget(ctx,t)}()
	}
	all.Wait()
}

func (rt *runtimeBridge) disposeTarget(ctx context.Context,t target) {
	expr:=`(() => {
if (window.__AGUsageMonitorBridge?.token===`+js(rt.token)+`) {
 const config=window.__AGUsageMonitorContextWindows;
 if (config?.bootId===`+js(rt.token)+`) config.dispose?.();
 window.__AGUsageMonitorOverlay?.dispose?.();
 delete window.__AGUsageMonitorBridge;
}
})()`
	_ = eval(ctx,t,expr,false,nil)
}

func (b *Controller) applyContextPrefs(ctx context.Context,t target,bootID string,prefs jsonx.Object) bool {
	if len(prefs)==0 {
		expr:=`(() => {const c=window.__AGUsageMonitorContextWindows; if (c?.bootId===`+js(bootID)+`) c.dispose?.();})()`
		return eval(ctx,t,expr,false,nil)==nil
	}
	file:=filepath.Join(b.service.Paths.Panel,"backend","context-windows.mjs")
	src,err:=b.service.Assets.Read(file)
	if err!=nil {return false}
	mod:=string(src)
	begin:=strings.Index(mod,"export function isContextWindowModelId(")
	end:=strings.Index(mod,"export function createContextWindowSyncExpression(")
	if begin<0 || end<=begin {return false}
	code:=strings.ReplaceAll(mod[begin:end],"export function ","function ")
	expr:="(() => {"+code+"\nreturn syncHostContextWindows("+js(prefs)+","+js(bootID)+", '__AGUsageMonitorContextWindows');})()"
	return eval(ctx,t,expr,true,nil)==nil
}

var relayClient=&http.Client{Transport:devTransport}

func (b *Controller) relay(ctx context.Context,rt *runtimeBridge,endpoint string,batch []jsonx.Object) []jsonx.Object {
	out:=make([]jsonx.Object,0,len(batch))
	for _,v:=range batch[:min(8,len(batch))] {
		id:=jsonx.Str(v["id"]);if id=="" {continue}
		item:=jsonx.Object{"id":id,"ok":false,"status":400,"error":"Invalid bridge request"}
		path,err:=url.ParseRequestURI(jsonx.Str(v["path"]))
		method:=jsonx.First(v["method"],http.MethodGet)
		if err==nil && path.Host=="" && !path.IsAbs() && strings.HasPrefix(path.Path,"/api/") &&
			(method==http.MethodGet || method==http.MethodPost) {
			body,_:=json.Marshal(v["body"])
			request,err:=http.NewRequestWithContext(ctx,method,"http://127.0.0.1:"+strconv.Itoa(rt.port)+path.RequestURI(),bytes.NewReader(body))
			if err==nil {
				request.Header.Set("X-Usage-Monitor-Token",rt.token)
				request.Header.Set("X-Usage-Monitor-Endpoint",endpoint)
				request.Header.Set("Content-Type","application/json")
				res,err:=relayClient.Do(request)
				if err==nil {
					var data jsonx.Object
					err=json.NewDecoder(io.LimitReader(res.Body,12<<20)).Decode(&data)
					res.Body.Close()
					item["status"],item["data"]=res.StatusCode,data
					if err==nil && res.StatusCode>=200 && res.StatusCode<300 {item["ok"]=true;delete(item,"error")} else {
						item["error"]=jsonx.First(data["error"],http.StatusText(res.StatusCode))
					}
				} else if !errors.Is(err,context.Canceled) {item["error"]=err.Error()}
			}
		}
		out=append(out,item)
	}
	return out
}
