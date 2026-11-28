package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/ls"
	"usage-monitor/internal/nodefallback"
	"usage-monitor/internal/paths"
	"usage-monitor/internal/settings"
	"usage-monitor/internal/telemetry"
	"usage-monitor/internal/web"
)

type remoteHost struct {
	builder *telemetry.Builder
	authority, label string
	cancel context.CancelFunc
	tunnel *nodefallback.SSHTunnel
	nextProbe time.Time
	mu sync.RWMutex
	direct *ls.Client
	baseURL, csrf string
	frames []target
}

func (r *remoteHost) call(ctx context.Context, method string, data jsonx.Object) (jsonx.Object,error) {
	r.mu.RLock()
	direct, frames := r.direct, r.frames
	r.mu.RUnlock()
	if direct != nil {
		if out,err := direct.Call(ctx,method,data); err == nil { return out,nil }
	}
	for _, t := range frames {
		var out jsonx.Object
		if err := eval(ctx,t,rendererRPC(method,data),true,&out); err == nil && out != nil { return out,nil }
		if ctx.Err()!=nil { return nil,ctx.Err() }
	}
	return nil,ls.ErrOffline
}

func (r *remoteHost) setConnection(conn *nodefallback.SSHConnection, frames []target) {
	var base,csrf string
	if conn!=nil && conn.OK {
		u,err:=url.Parse(conn.BaseURL)
		if err==nil && (u.Scheme=="http" || u.Scheme=="https") && web.Loopback(u.Hostname()) &&
			u.Port()!="" && u.User==nil && (u.Path=="" || u.Path=="/") && u.RawQuery=="" && u.Fragment=="" {
			base,csrf=conn.BaseURL,conn.CSRFToken
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if base!=r.baseURL || csrf!=r.csrf {
		r.baseURL,r.csrf,r.direct=base,csrf,nil
		if base!="" {r.direct=ls.New(base,csrf,nil)}
	}
	r.frames=frames
}

func (r *remoteHost) close() {
	r.cancel()
	_ = r.builder.Close()
}

func (b *Controller) remoteSnapshot(ctx context.Context,id string,opt telemetry.Options) (jsonx.Object,error) {
	b.mu.RLock()
	r := b.remotes[id]
	b.mu.RUnlock()
	if r==nil {return nil,nil}
	return r.builder.Snapshot(ctx,opt)
}

var sshTitle = regexp.MustCompile(`(?i)\[SSH:\s*([^\]\r\n]+)\]`)

type remoteAuthority struct {
	url,title,authority string
	unsupported bool
	expires time.Time
}

const authorityProbe = `(() => {
const c = window.vscode?.context?.configuration?.();
const w = c?.folderUri || c?.workspace?.configPath;
return [c?.remoteAuthority || window.__APP_CONFIG__?.remoteAuthority || '',
  typeof w === 'string' ? w : (w?.external || w?.authority || ''), document.title];
})()`

func discoverAuthority(ctx context.Context,t target) (string,bool) {
	var values []string
	_ = eval(ctx,t,authorityProbe,false,&values)
	values=append(values,t.Title)
	for _, raw := range values {
		value := strings.TrimSpace(raw)
		if strings.HasPrefix(strings.ToLower(value),"vscode-remote://") {
			value,_,_=strings.Cut(value[len("vscode-remote://"):],"/")
		}
		valueLower:=strings.ToLower(value)
		switch {
		case strings.HasPrefix(valueLower,"ssh-remote+") && len(value)>len("ssh-remote+"):
			return value,false
		case strings.HasPrefix(valueLower,"wsl+"),strings.HasPrefix(valueLower,"dev-container+"),strings.HasPrefix(valueLower,"attached-container+"):
			return "",true
		}
		if match:=sshTitle.FindStringSubmatch(value);len(match)>1 {return "ssh-remote+"+strings.TrimSpace(match[1]),false}
	}
	return "",false
}

func (b *Controller) remoteTargets(ctx,ownerCtx context.Context,rt *runtimeBridge,targets []target,cfg settings.Values) []target {
	next:=make(map[string]*remoteHost)
	skip:=make(map[string]bool)
	observed:=make(map[string]remoteAuthority)
	type workbenchKey struct { port int; id string }
	parents:=make(map[workbenchKey]string)
	now:=time.Now()
	for i,t:=range targets {
		if !t.ide {continue}
		parents[workbenchKey{t.port,t.ID}]=t.WS
		entry:=rt.authorities[t.WS]
		if entry.url!=t.URL || entry.title!=t.Title || now.After(entry.expires) {
			authority,unsupported:=discoverAuthority(ctx,t)
			entry=remoteAuthority{t.URL,t.Title,authority,unsupported,now.Add(6*time.Second)}
		}
		observed[t.WS]=entry
		authority:=entry.authority
		if entry.unsupported || authority!="" && cfg["enableRemoteSshTelemetry"]==false {
			skip[t.WS]=true
			continue
		}
		if authority=="" {continue}
		hash:=sha256.Sum256([]byte(strings.ToLower(authority)))
		id:="ssh-"+hex.EncodeToString(hash[:8])
		t.endpointID=id
		r:=next[id]
		if r==nil {
			if len(next)>=4 {skip[t.WS]=true;continue}
			r=rt.remotes[id]
			if r==nil {
				workerCtx,cancel:=context.WithCancel(ownerCtx)
				label,_:=url.PathUnescape(strings.TrimPrefix(authority,"ssh-remote+"))
				r=&remoteHost{cancel:cancel,authority:authority,label:jsonx.First(label,authority)}
				r.builder=telemetry.NewRemote(b.service.Paths,b.service.Settings,ls.NewRemote(r.call),id,r.label)
				r.tunnel,_=nodefallback.StartSSHTunnel(workerCtx,b.service.Paths)
			}
			next[id]=r
		}
		t.endpointLabel=r.label
		targets[i]=t
	}
	hostFrames:=make(map[string][]target)
	for _,f:=range targets {
		if !f.frame {continue}
		parent:=parents[workbenchKey{f.port,f.workbenchID}]
		if parent=="" || skip[parent] {continue}
		if i:=slices.IndexFunc(targets,func(t target)bool{return t.WS==parent});i>=0 && targets[i].endpointID!="" {
			id:=targets[i].endpointID
			hostFrames[id]=append(hostFrames[id],f)
		}
	}
	for i,t:=range targets {
		if !t.ide || skip[t.WS] || t.endpointID=="" {continue}
		r:=next[t.endpointID]
		hasFrame:=false
		for j,f:=range targets {
			if !f.frame || f.port!=t.port || f.workbenchID!=t.ID {continue}
			f.endpointID,f.endpointLabel=t.endpointID,t.endpointLabel
			targets[j]=f
			hasFrame=true
		}
		frames:=hostFrames[t.endpointID]
		origins:=make([]string,0,len(frames))
		for _,f:=range frames {
			u,_:=url.Parse(f.URL)
			origin:=u.Scheme+"://"+u.Host
			if !slices.Contains(origins,origin) {origins=append(origins,origin)}
		}
		var conn *nodefallback.SSHConnection
		if r.tunnel!=nil {
			conn,_=r.tunnel.Latest()
			if !now.Before(r.nextProbe) {
				r.tunnel.Probe(r.authority,origins,t.vsCode && len(frames)==0)
				r.nextProbe=now.Add(12*time.Second)
			}
		}
		r.setConnection(conn,frames)
		if t.vsCode && !hasFrame {
			switch {
			case conn!=nil && conn.Capabilities.HasVsCodeExt:
			case conn!=nil && conn.Capabilities.HasCli && conn.Capabilities.HasCliPlugin:
				targets[i].forceTopbar=true
			default:
				skip[t.WS]=true
			}
		}
	}
	out:=targets[:0]
	for _,t:=range targets {
		if skip[t.WS] {continue}
		if t.frame && skip[parents[workbenchKey{t.port,t.workbenchID}]] {continue}
		out=append(out,t)
	}
	b.mu.Lock()
	b.remotes=next
	b.mu.Unlock()
	for id,r:=range rt.remotes {
		if next[id]==nil {r.close()}
	}
	rt.remotes,rt.authorities=next,observed
	return out
}

type vsCodeSupport struct {
	stable, insiders, portable, cli, installed bool
	next time.Time
}

func (v *vsCodeSupport) refresh(p paths.Paths) {
	now:=time.Now()
	if now.Before(v.next) {return}
	v.next=now.Add(time.Minute)
	extensions:=func(root string)bool {
		list,_:=os.ReadDir(root)
		for _, e:=range list {
			name:=strings.ToLower(e.Name())
			if name=="google.google-antigravity" || strings.HasPrefix(name,"google.google-antigravity-") {return true}
		}
		return false
	}
	v.stable=extensions(filepath.Join(p.Home,".vscode","extensions"))
	v.insiders=extensions(filepath.Join(p.Home,".vscode-insiders","extensions"))
	v.portable=false
	if dir:=os.Getenv("VSCODE_EXTENSIONS");dir!="" {v.portable=extensions(dir)}
	if dir:=os.Getenv("VSCODE_PORTABLE");dir!="" {v.portable=v.portable || extensions(filepath.Join(dir,"extensions"))}
	_,err:=os.Stat(filepath.Join(p.Gemini,"antigravity-cli","plugins","usage-monitor","plugin.json"))
	v.cli=err==nil
	v.installed=v.stable || v.insiders || v.portable
	for _,name:=range []string{".vscode",".vscode-insiders"} {
		if _,err:=os.Stat(filepath.Join(p.Home,name));err==nil {v.installed=true;break}
	}
}

func (v vsCodeSupport) hasExtension(t target) bool {
	if strings.Contains(strings.ToLower(t.URL),"insiders") {return v.insiders || v.portable}
	return v.stable || v.portable
}
