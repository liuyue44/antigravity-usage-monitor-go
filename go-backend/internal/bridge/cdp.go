// Package bridge owns the Monitor Window Overlay and its loopback API.
package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/paths"
	"usage-monitor/internal/settings"
	"usage-monitor/internal/web"
)

type target struct {
	ID string `json:"id"`
	Parent string `json:"parentId"`
	Opener string `json:"openerId"`
	Type string `json:"type"`
	Title string `json:"title"`
	URL string `json:"url"`
	WS string `json:"webSocketDebuggerUrl"`
	port int
	ide,frame,vsCode,swarm,forceTopbar bool
	route string
	workbenchID, endpointID, endpointLabel string
}

var routeID=regexp.MustCompile(`(?i)/c/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})([/?#]|$)`)
var workbench=regexp.MustCompile(`(?i)^vscode-file://vscode-app/.+/workbench(\.esm|-jetski-agent)?\.html([?#]|$)`)
var vsCodePath=regexp.MustCompile(`(?i)visual[\s-]+studio[\s-]+code|microsoft\s+vs\s+code|code\s*-?\s*insiders|/(code|code-insiders|vscode(-[a-z0-9._-]+)?)/resources/app/`)
var devTransport=&http.Transport{DisableKeepAlives:true}
var devHTTP=&http.Client{Transport:devTransport,Timeout:950*time.Millisecond,
	CheckRedirect:func(*http.Request,[]*http.Request)error{return http.ErrUseLastResponse}}

func debuggerFiles(p paths.Paths) []string {
	if f:=strings.TrimSpace(os.Getenv("ANTIGRAVITY_DEVTOOLS_PORT_FILE"));f!="" {return []string{f}}
	var dirs []string
	base:=filepath.Join(p.Home,".config")
	switch runtime.GOOS {
	case "windows":
		dirs=[]string{jsonx.First(os.Getenv("APPDATA"),filepath.Join(p.Home,"AppData","Roaming")),
			jsonx.First(os.Getenv("LOCALAPPDATA"),filepath.Join(p.Home,"AppData","Local"))}
	case "darwin":dirs=[]string{filepath.Join(p.Home,"Library","Application Support"),base}
	default:
		dirs=[]string{base}
		if s:=os.Getenv("XDG_CONFIG_HOME");s!="" && s!=base {dirs=append([]string{s},dirs...)}
		for _,parent:=range []struct{path string;after []string}{
			{filepath.Join(p.Home,".var","app"),[]string{"config"}},
			{filepath.Join(p.Home,"snap"),[]string{"current",".config"}},
		} {
			fs,_:=os.ReadDir(parent.path)
			for _,f:=range fs {
				if f.IsDir() && strings.Contains(strings.ToLower(f.Name()),"antigravity") {
					dirs=append(dirs,filepath.Join(append([]string{parent.path,f.Name()},parent.after...)...))
				}
			}
		}
	}
	var files []string
	for _,dir:=range dirs {
		for _,name:=range []string{"Antigravity","Antigravity IDE","antigravity","antigravity-ide","Code","Code - Insiders"} {
			f:=filepath.Join(dir,name,"DevToolsActivePort")
			if runtime.GOOS=="windows" {
				if slices.ContainsFunc(files,func(v string)bool{return strings.EqualFold(v,f)}) {continue}
			}
			files=append(files,f)
		}
	}
	if dir:=os.Getenv("VSCODE_PORTABLE");dir!="" {files=append(files,filepath.Join(dir,"user-data","DevToolsActivePort"))}
	return files
}

func fromURL(address string) string {
	if m:=routeID.FindStringSubmatch(address);len(m)>1 {return m[1]}
	return ""
}

func targetsAt(ctx context.Context,port int) ([]target,error) {
	u:="http://127.0.0.1:"+strconv.Itoa(port)+"/json/list"
	req,err:=http.NewRequestWithContext(ctx,http.MethodGet,u,nil)
	if err!=nil{return nil,err}
	res,err:=devHTTP.Do(req);if err!=nil{return nil,err};defer res.Body.Close()
	if res.StatusCode!=200 {return nil,fmt.Errorf("DevTools HTTP %d",res.StatusCode)}
	var all []target
	if err:=json.NewDecoder(io.LimitReader(res.Body,1<<20)).Decode(&all);err!=nil {return nil,err}
	var pages,frames,swarm []target
	for _,t:=range all {
		if t.ID=="" {continue}
		t.swarm=(t.Type=="iframe" || t.Type=="webview") && strings.HasPrefix(strings.ToLower(t.URL),"plugin://swarm--swarm_board-")
		if t.swarm && t.WS=="" {t.WS="ws://127.0.0.1:"+strconv.Itoa(port)+"/devtools/page/"+url.PathEscape(t.ID)}
		w,err:=url.Parse(t.WS)
		if err!=nil || w.User!=nil || w.Scheme!="ws" || !web.Loopback(w.Hostname()) || w.Port()!=strconv.Itoa(port) || !strings.HasPrefix(w.Path,"/devtools/") {continue}
		u,err:=url.Parse(t.URL)
		if err!=nil || u.User!=nil {continue}
		local:=(u.Scheme=="http" || u.Scheme=="https") && u.Port()!="" && web.Loopback(u.Hostname())
		t.port=port
		t.route=fromURL(t.URL)
		t.vsCode=strings.EqualFold(u.Query().Get("extensionVariant"),"vs-code") ||
			!strings.Contains(strings.ToLower(u.Path),"antigravity") && vsCodePath.MatchString(u.Path)
		if t.swarm {swarm=append(swarm,t);continue}
		switch t.Type {
		case "page":
			t.ide=workbench.MatchString(t.URL)
			if t.ide || local && u.Scheme=="https" {pages=append(pages,t)}
		case "iframe","webview":
			if local && (t.route!="" || u.Query().Has("extensionView") || u.Query().Has("extensionVariant")) {
				t.frame=true;frames=append(frames,t)
			}
		}
	}
	ideCount:=0
	for _,t:=range pages {if t.ide {ideCount++}}
	for i,p:=range pages {
		if !p.ide {continue}
		for j,f:=range frames {
			if f.Parent==p.ID || f.Opener==p.ID || ideCount==1 && f.Parent=="" && f.Opener=="" {
				frames[j].workbenchID,frames[j].vsCode=p.ID,f.vsCode||p.vsCode
				if f.route!="" && pages[i].route=="" {pages[i].route=f.route}
			}
		}
	}
	return append(append(pages,frames...),swarm...),nil
}

func eval(ctx context.Context, t target, expr string, wait bool, out any) error {
	if ctx.Err()!=nil {return ctx.Err()}
	budget:=3*time.Second
	if wait {budget=5500*time.Millisecond}
	ctx,cancel:=context.WithTimeout(ctx,budget);defer cancel()
	d:=websocket.Dialer{HandshakeTimeout:950*time.Millisecond}
	ws,res,err:=d.DialContext(ctx,t.WS,nil)
	if err!=nil {
		if res!=nil && res.Body!=nil {res.Body.Close()}
		return err
	}
	defer ws.Close()
	stop:=context.AfterFunc(ctx,func(){_ = ws.Close()})
	defer stop()
	deadline,_:=ctx.Deadline()
	_ = ws.SetReadDeadline(deadline)
	_ = ws.SetWriteDeadline(deadline)
	ws.SetReadLimit(24<<20)
	if err:=ws.WriteJSON(jsonx.Object{"id":1,"method":"Runtime.evaluate","params":jsonx.Object{
		"expression":expr,"returnByValue":true,"awaitPromise":wait,"userGesture":false,
	}});err!=nil {return err}
	for {
		var result struct {
			ID int
			Error *struct{Message string}
			Result struct {
				ExceptionDetails json.RawMessage
				Result struct { Value json.RawMessage }
			}
		}
		if err:=ws.ReadJSON(&result);err!=nil {return err}
		if result.ID!=1 {continue}
		if result.Error!=nil {return errors.New(result.Error.Message)}
		if len(result.Result.ExceptionDetails)!=0 && string(result.Result.ExceptionDetails)!="null" {return errors.New("CDP evaluation threw an exception")}
		if out!=nil && len(result.Result.Result.Value)!=0 {return json.Unmarshal(result.Result.Result.Value,out)}
		return nil
	}
}

func js(v any) string {b,_:=json.Marshal(v);return string(b)}

func themeExpression() string {
	return `(() => {
const root = document.documentElement, body = document.body, wb = document.querySelector('.monaco-workbench');
const nodes = [root, body, wb].filter(Boolean).map(node => getComputedStyle(node));
const get = (...keys) => { for (const k of keys) for (const n of nodes) {
  const v = n.getPropertyValue(k).trim(); if (v) return v;
} return ''; };
const vars = {};
for (const key of `+js(settings.ThemeVars)+`) {const v = get(key); if (v) vars[key] = v;}
const mapped = {
  '--background': ['--vscode-sideBar-background','--vscode-editor-background'],
  '--card': ['--vscode-editorWidget-background','--vscode-sideBar-background'],
  '--foreground': ['--vscode-foreground','--vscode-editor-foreground'],
  '--muted-foreground': ['--vscode-descriptionForeground'],
  '--border': ['--vscode-widget-border','--vscode-panel-border'],
  '--primary': ['--vscode-textLink-foreground','--vscode-button-background'],
  '--destructive': ['--vscode-errorForeground'],
  '--font-sans': ['--vscode-font-family'], '--font-mono': ['--vscode-editor-font-family']
};
for (const [k, keys] of Object.entries(mapped)) if (!vars[k]) { const v = get(...keys); if (v) vars[k] = v; }
const mode = (body?.className || '') + ' ' + (root.dataset.theme || '');
const colorScheme = /vscode-light|vs-light|\blight\b/.test(mode) ? 'light' : /dark|\bhc-black\b/.test(mode) ? 'dark'
  : (nodes[0]?.colorScheme === 'dark' || nodes[0]?.colorScheme === 'light' ? nodes[0].colorScheme : (matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'));
return {vars, colorScheme};
})()`
}

const domRoute=`(() => {
 const pattern = /\/c\/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})(?:[/?#]|$)/i;
 let m = pattern.exec(location.href);
 if (m) return m[1];
 for (const frame of document.querySelectorAll('iframe')) {
   try { m = pattern.exec(frame.contentWindow?.location?.href || frame.src); } catch { m = pattern.exec(frame.src); }
   if (m && frame.getBoundingClientRect().width > 0) return m[1];
 }
 return '';
})()`

func rendererRPC(method string,data jsonx.Object) string {
	if data==nil {data=jsonx.Object{}}
	return `(async () => {
  const p = '/exa.language_server_pb.LanguageServerService/' + `+js(method)+`;
  if (!/^https?:\/\/(127\.0\.0\.1|localhost|\[::1\]):\d+$/.test(location.origin)) return null;
  const headers = {'Content-Type':'application/json'};
  const csrf = window.__APP_CONFIG__?.csrfToken || window.__AGUsageMonitorContextWindows?.observedCsrfToken;
  if (csrf) headers['x-codeium-csrf-token'] = csrf;
  const payload = `+js(data)+`;
  try {
    const r = await fetch(p, {method:'POST', headers, credentials:'same-origin',
      body:JSON.stringify(payload),signal:AbortSignal.timeout(2200)});
    if (r.ok) return await r.json();
  } catch {}
  return await new Promise(resolve => {
    const ws = new WebSocket((location.protocol === 'https:' ? 'wss://' : 'ws://') + location.host + '/connect-websocket');
    const streamId = 'usage-monitor-' + Math.random().toString(36).slice(2);
    const finish = val => { clearTimeout(timer); ws.close(); resolve(val); };
    const timer = setTimeout(() => finish(null), 2400);
    ws.onopen = () => ws.send(JSON.stringify({type:'start',stream:false,procedure:p,streamId,payload}));
    ws.onerror = () => finish(null);
    ws.onmessage = ({data}) => {
      try {
        const m = JSON.parse(data);
        if (m.streamId !== streamId) return;
        if (m.payload && !m.error) finish(m.payload);
        else if (m.error || m.type === 'end') finish(null);
      } catch {}
    };
  });
})()`
}
