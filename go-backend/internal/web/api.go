// Package web binds the common panel API to the three HTTP security contexts.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"usage-monitor/internal/export"
	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/nodefallback"
	"usage-monitor/internal/paths"
	"usage-monitor/internal/settings"
	"usage-monitor/internal/telemetry"
)

type Service struct {
	Paths paths.Paths
	Settings *settings.Store
	Telemetry *telemetry.Builder
	Files export.Files
	Assets Assets
	Changed func()
	RemoteTelemetry func(context.Context,string,telemetry.Options) (jsonx.Object,error)
	manager sync.Mutex
	reclaimedColdHeap atomic.Bool
}

func New(p paths.Paths,s *settings.Store,t *telemetry.Builder) *Service {
	return &Service{Paths:p,Settings:s,Telemetry:t,Files:export.Files{Paths:p}}
}

const get="GET"
const post="POST"

// Mirrors BRIDGE_API_ROUTE_DEFS. Host SDK routes are registered separately.
var routes=map[string]string{
	"/api/telemetry":get,"/api/settings":post,"/api/accounts":get,"/api/accounts/update":post,
	"/api/context-window":post,"/api/settings/reset":post,"/api/cache/rebuild":post,"/api/cloud-sync":post,
	"/api/fx-sync":post,"/api/plugin-update":post,"/api/bridge/relaunch":post,"/api/session-migration/catalog":get,
	"/api/session-migration/migrate":post,"/api/export-file":post,"/api/reveal-file":post,"/api/quota-reservation/log":get,
	"/api/host-i18n":"GET, POST","/api/sessions/list":get,"/api/sessions/cleanup-preview":post,"/api/sessions/delete":post,
	"/api/sessions/redact-ledger":post,"/api/sessions/reveal":post,
}

func jsonResponse(w http.ResponseWriter,status int,data any) {
	w.Header().Set("Content-Type","application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func apiError(w http.ResponseWriter,status int,message string) {
	jsonResponse(w,status,jsonx.Object{"ok":false,"error":message})
}

func readData(w http.ResponseWriter,r *http.Request) (jsonx.Object,error) {
	v:=jsonx.Object{}
	for k,values:=range r.URL.Query() {
		if len(values)>0 && !strings.EqualFold(k,"token") {v[k]=values[len(values)-1]}
	}
	if r.Method==post && r.Body!=nil {
		var data jsonx.Object
		decoder:=json.NewDecoder(http.MaxBytesReader(w,r.Body,12<<20))
		decoder.UseNumber()
		if err:=decoder.Decode(&data);err!=nil && !errors.Is(err,io.EOF) {return nil,err}
		if err:=decoder.Decode(new(any));err!=io.EOF {return nil,errors.New("expected one JSON object")}
		for k,x:=range data {if !strings.EqualFold(k,"token") {v[k]=x}}
	}
	if k:=r.Header.Get("X-Usage-Monitor-Endpoint");k!="" {v["endpointId"]=k}
	return v,nil
}

func (s *Service) dispatch(w http.ResponseWriter,r *http.Request,v jsonx.Object) {
	path,method,ctx:=r.URL.Path,r.Method,r.Context()
	if id:=jsonx.Str(v["endpointId"]);id!="" && id!="local" && path=="/api/telemetry" && s.RemoteTelemetry!=nil {
		out,err:=s.RemoteTelemetry(ctx,id,telemetry.Parse(v))
		if err!=nil {apiError(w,502,err.Error());return}
		if out==nil {
			jsonResponse(w,404,jsonx.Object{"ok":false,"error":"Endpoint unavailable","endpointId":id,"retryable":true})
		} else {jsonResponse(w,200,out)}
		return
	}
	if nodefallback.Required(path,v) {
		s.manager.Lock()
		res,err:=nodefallback.Call(ctx,s.Paths,path,method,v)
		s.manager.Unlock()
		if err!=nil {apiError(w,502,err.Error());return}
		if method==post && res.Status>=200 && res.Status<300 {
			s.Telemetry.Invalidate()
			if s.Changed!=nil {s.Changed()}
		}
		for k,value:=range res.Headers {w.Header().Set(k,value)}
		w.Header().Set("Content-Type",res.ContentType)
		w.WriteHeader(res.Status)
		_,_ = io.WriteString(w,res.Body)
		return
	}
	if id:=jsonx.Str(v["endpointId"]);id!="" && id!="local" {
		// Settings and catalogs are shared; remote history lives in a separate ledger.
		switch path {
		case "/api/settings","/api/settings/reset","/api/cloud-sync","/api/fx-sync":
		default:
			jsonResponse(w,404,jsonx.Object{"ok":false,"error":"Endpoint unavailable","endpointId":id,"retryable":true})
			return
		}
	}
	var status int=200
	var out any
	var err error
	switch path {
	case "/api/telemetry":
		out,err=s.Telemetry.Snapshot(ctx,telemetry.Parse(v))
	case "/api/settings":
		switch {
		case v["__hostThemeAction"]=="cache":
			var t jsonx.Object
			t,err=settings.SaveTheme(s.Paths.File(settings.HostTheme),jsonx.Obj(v["payload"]),"preload")
			if t==nil && err==nil {out=jsonx.Object{"ok":false,"hostTheme":settings.ReadTheme(s.Paths.File(settings.HostTheme))}} else {
				out=jsonx.Object{"ok":err==nil,"hostTheme":t}
			}
		case v["__exportFileAction"]=="save": status,out=s.Files.Save(payload(v))
		case v["__exportFileAction"]=="reveal": status,out=s.Files.Reveal(payload(v))
		case v["__quotaReservationAction"]=="log": out=telemetry.QuotaLog(s.Paths)
		case v["__fxAction"]=="sync": out=s.fx(ctx)
		default:
			out,err=s.Settings.Update(v,false)
			if err==nil && s.Changed!=nil {s.Changed()}
		}
	case "/api/settings/reset":
		out,err=s.Settings.Update(nil,true)
		if err==nil && s.Changed!=nil {s.Changed()}
	case "/api/cache/rebuild":
		var n int;n,err=s.Telemetry.Rebuild(ctx)
		out=jsonx.Object{"ok":err==nil,"endpointId":"local","clearedAt":time.Now().UnixMilli(),"totalLive":n}
	case "/api/cloud-sync":
		c,e:=export.Cloud(ctx,s.Paths);s.Telemetry.SyncResult("cloud",e)
		out=jsonx.Object{"ok":e==nil,"cloudStatus":c}
	case "/api/fx-sync": out=s.fx(ctx)
	case "/api/export-file": status,out=s.Files.Save(v)
	case "/api/reveal-file": status,out=s.Files.Reveal(v)
	case "/api/quota-reservation/log": out=telemetry.QuotaLog(s.Paths)
	default:apiError(w,404,"Not found");return
	}
	if err!=nil {apiError(w,500,err.Error());return}
	jsonResponse(w,status,out)
	// Release the cold scan's scratch memory after sending the first full snapshot.
	if path=="/api/telemetry" && jsonx.Str(v["scope"])=="" && s.reclaimedColdHeap.CompareAndSwap(false,true) {
		debug.FreeOSMemory()
	}
}

func payload(v jsonx.Object) jsonx.Object {
	if d:=jsonx.Obj(v["payload"]);d!=nil {return d}
	return v
}

func (s *Service) fx(ctx context.Context) any {
	status,err:=export.FX(ctx,s.Paths);s.Telemetry.SyncResult("fx",err)
	return jsonx.Object{"ok":err==nil,"fxStatus":status}
}

func agentAPI(w http.ResponseWriter,r *http.Request,v jsonx.Object) {
	var args []string
	id,msg:=jsonx.Str(v["conversationId"]),jsonx.Str(v["message"])
	invalidArg:=func(s string)bool{return s=="" || strings.HasPrefix(s,"-") || strings.ContainsRune(s,0)}
	switch r.URL.Path {
	case "/_sidecar/send-message":
		if invalidArg(id) || msg=="" {apiError(w,400,"Expected conversationId and message");return}
		args=append(args,"send-message")
		if title:=jsonx.Str(v["title"]);title!="" {args=append(args,"--title",title)}
		args=append(args,id,msg)
	case "/_sidecar/new-conversation":
		if msg=="" {apiError(w,400,"Expected message");return}
		model:=jsonx.First(v["model"],"flash")
		args=[]string{"new-conversation","--model",model,msg}
	case "/_sidecar/get-conversation-metadata":
		if invalidArg(id) {apiError(w,400,"Expected conversationId");return}
		args=[]string{"get-conversation-metadata",id}
	default:apiError(w,404,"Not found");return
	}
	exe:=os.Getenv("ANTIGRAVITY_AGENTAPI_EXE")
	if exe!="" {args=append([]string{"agentapi"},args...)} else {exe="agentapi"}
	ctx,cancel:=context.WithTimeout(r.Context(),20*time.Second);defer cancel()
	cmd:=exec.CommandContext(ctx,exe,args...)
	hide(cmd)
	if project:=jsonx.Str(v["projectId"]);project!="" {cmd.Env=append(os.Environ(),"ANTIGRAVITY_PROJECT_ID="+project)}
	out,err:=cmd.Output()
	if err!=nil {apiError(w,500,err.Error());return}
	var response any=jsonx.Object{}
	if len(strings.TrimSpace(string(out)))>0 {
		if err:=json.Unmarshal(out,&response);err!=nil {apiError(w,500,"Invalid agentapi response");return}
	}
	jsonResponse(w,200,response)
}
