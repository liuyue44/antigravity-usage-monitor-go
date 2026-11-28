package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/settings"
)

type Mode uint8
const (
	Sidecar Mode=iota
	Bridge
	Standalone
)

const noStore="no-store, no-cache, must-revalidate"
const cookieName="ag_um_token"

func SecureEqual(candidate, expected string) bool {
	if expected=="" || candidate=="" {return false}
	a,b:=sha256.Sum256([]byte(candidate)),sha256.Sum256([]byte(expected))
	return subtle.ConstantTimeCompare(a[:],b[:])==1
}

func Loopback(host string) bool {
	host=strings.Trim(strings.TrimSpace(host),"[]")
	return strings.EqualFold(host,"localhost") || net.ParseIP(host).IsLoopback()
}

func netHost(host string) (string,string) {
	if h,p,e:=net.SplitHostPort(host);e==nil {return h,p}
	return host,""
}

func localRequest(r *http.Request,webview bool) bool {
	host,port:=netHost(r.Host)
	if !Loopback(host) {return false}
	org:=r.Header.Get("Origin")
	if org=="" {return true}
	u,err:=url.Parse(org)
	if err!=nil || u.User!=nil || u.RawQuery!="" || u.Fragment!="" || u.Path!="" {return false}
	if webview && u.Scheme=="vscode-webview" && u.Host!="" {return true}
	if (u.Scheme!="http" && u.Scheme!="https") || !Loopback(u.Hostname()) {return false}
	if port=="" {return u.Port()==""}
	p:=u.Port()
	if p=="" {p="80"; if u.Scheme=="https" {p="443"}}
	return p==port
}

func browserBridgeOrigin(raw string) bool {
	u,err:=url.Parse(raw)
	if err!=nil || u.User!=nil || u.Path!="" || u.RawQuery!="" || u.Fragment!="" {return false}
	if u.Scheme=="vscode-file" && u.Host=="vscode-app" {return true}
	if u.Scheme=="vscode-webview" && u.Host!="" {return true}
	return (u.Scheme=="http" || u.Scheme=="https") && u.Port()!="" && Loopback(u.Hostname())
}

func sameOrigin(r *http.Request) bool {
	if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"),"cross-site") {return false}
	o:=r.Header.Get("Origin")
	if o=="" {return true}
	u,err:=url.Parse(o)
	return err==nil && u.User==nil && (u.Scheme=="http" || u.Scheme=="https") && strings.EqualFold(u.Host,r.Host)
}

func watchRequest(r *http.Request, allow string) bool {
	if allow=="GET, POST" {return r.Method==get || r.Method==post}
	return r.Method==allow
}

func (s *Service) Handler(mode Mode,token string) http.Handler {
	mac:=hmac.New(sha256.New,[]byte("ag-usage-monitor-standalone-cookie-v1"))
	_,_ = io.WriteString(mac,token)
	cookieValue:=hex.EncodeToString(mac.Sum(nil))
	return http.HandlerFunc(func(w http.ResponseWriter,r *http.Request) {
		w.Header().Set("Cache-Control",noStore)
		w.Header().Set("X-Content-Type-Options","nosniff")
		path:=r.URL.Path
		if mode==Bridge {
			h,_:=netHost(r.Host)
			if !Loopback(h) {apiError(w,403,"Forbidden host");return}
			if origin:=r.Header.Get("Origin");origin!="" {
				if !browserBridgeOrigin(origin) {apiError(w,403,"Forbidden origin");return}
				w.Header().Set("Access-Control-Allow-Origin",origin)
				w.Header().Set("Vary","Origin")
				w.Header().Set("Access-Control-Allow-Methods","GET, POST, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers","Content-Type, X-Usage-Monitor-Token, X-Usage-Monitor-Endpoint")
				w.Header().Set("Access-Control-Allow-Private-Network","true")
			}
			if r.Method==http.MethodOptions {w.WriteHeader(204);return}
			if !SecureEqual(r.Header.Get("X-Usage-Monitor-Token"),token) {apiError(w,401,"unauthorized");return}
			if path=="/api/bridge-route-ping" && r.Method==post {
				if s.Changed!=nil {s.Changed()}
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		if mode==Sidecar {
			if path!="/preload.js" && r.Method!=get && token!="" {
				given:=jsonx.First(r.Header.Get("X-Sidecar-Token"),r.URL.Query().Get("token"))
				if !SecureEqual(given,token) {apiError(w,401,"unauthorized");return}
			}
			if (strings.HasPrefix(path,"/api/") || strings.HasPrefix(path,"/_sidecar/")) && !localRequest(r,true) {
				apiError(w,403,"Forbidden host or origin");return
			}
			if path=="/api/accounts/update" && r.Header.Get("Origin")=="" && r.Header.Get("Sec-Fetch-Site")=="" && s.Telemetry.LS.Address()!="test.invalid" {
				apiError(w,403,"Forbidden non-webview account mutation");return
			}
		}
		if mode==Standalone && !s.standaloneAuth(w,r,token,cookieValue) {return}
		if mode!=Bridge && s.asset(w,r,mode) {return}
		allow:=routes[path]
		isAgent:=mode==Sidecar && (path=="/_sidecar/send-message" || path=="/_sidecar/new-conversation" || path=="/_sidecar/get-conversation-metadata")
		if isAgent {allow=post}
		if allow=="" {apiError(w,404,"Not found");return}
		if !watchRequest(r,allow) {
			w.Header().Set("Allow",allow);apiError(w,405,"Method Not Allowed");return
		}
		v,err:=readData(w,r)
		if err!=nil {
			var size *http.MaxBytesError
			if errors.As(err,&size) {apiError(w,413,"Request body too large")} else {apiError(w,400,"Invalid JSON request")}
			return
		}
		if isAgent {agentAPI(w,r,v);return}
		if mode==Standalone {
			if path=="/api/accounts" || path=="/api/accounts/update" || v["__accountAction"]!=nil {
				jsonResponse(w,403,jsonx.Object{"supported":false,"accounts":[]any{},"error":"unsupported"});return
			}
			if path=="/api/export-file" || path=="/api/reveal-file" || v["__exportFileAction"]!=nil {
				jsonResponse(w,403,jsonx.Object{"ok":false,"fallbackBrowser":true,"error":"Standalone web mode uses browser file download"});return
			}
		}
		s.dispatch(w,r,v)
	})
}

func (s *Service) language(r *http.Request) string {
	lang:=settings.Language(s.Settings.Get()["language"])
	if lang!="auto" && lang!="" {return lang}
	for _,item:=range strings.Split(r.Header.Get("Accept-Language"),",") {
		lang=settings.Language(strings.SplitN(item,";",2)[0]);if lang!="" && lang!="auto" {return lang}
	}
	return "en-US"
}

func (s *Service) asset(w http.ResponseWriter,r *http.Request,mode Mode) bool {
	name,contentType:=r.URL.Path,""
	switch name {
	case "/","/index.html":name,contentType="index.html","text/html; charset=utf-8"
	case "/preload.js":name,contentType="preload.js","application/javascript; charset=utf-8"
	case "/app.js":name,contentType="app.js","application/javascript; charset=utf-8"
	case "/styles.css":name,contentType="styles.css","text/css; charset=utf-8"
	case "/favicon.ico":w.WriteHeader(204);return true
	default:return false
	}
	if r.Method!=get && r.Method!=http.MethodHead {
		w.Header().Set("Allow","GET, HEAD");apiError(w,405,"Method Not Allowed");return true
	}
	var b []byte
	var err error
	switch name {
	case "index.html":
		var html string
		html,err=s.Assets.Index(s.Paths.Panel,s.Paths.File(settings.HostTheme))
		if mode==Standalone {html=localize(html,s.language(r))}
		b=[]byte(html)
	case "preload.js":
		if mode==Standalone {b=[]byte("/* standalone web mode */\n");break}
		for _,d:=range []string{
			filepath.Join(s.Paths.Gemini,"antigravity","lib"),
			filepath.Join(s.Paths.Home,".gemini","antigravity","lib"),
			filepath.Join(s.Paths.Gemini,"config"),
		} {
			b,err=s.Assets.Read(filepath.Join(d,"node_modules","sidecar_sdk",name))
			if err==nil {break}
		}
		if err!=nil {b,err=[]byte(preloadFallback),nil}
	default:b,err=s.Assets.Read(filepath.Join(s.Paths.Panel,name))
	}
	if err!=nil {apiError(w,404,"Panel asset unavailable");return true}
	w.Header().Set("Content-Type",contentType)
	w.Header().Set("Content-Length",strconv.Itoa(len(b)))
	if r.Method!=http.MethodHead {_,_ = w.Write(b)}
	return true
}

func (s *Service) standaloneAuth(w http.ResponseWriter,r *http.Request,token,cookie string) bool {
	if token=="" {
		h,_:=netHost(r.RemoteAddr)
		if !Loopback(h) || !localRequest(r,false) {apiError(w,403,"Forbidden host or origin");return false}
		return true
	}
	setCookie:=func(){
		http.SetCookie(w,&http.Cookie{Name:cookieName,Value:cookie,Path:"/",HttpOnly:true,SameSite:http.SameSiteStrictMode,Secure:r.TLS!=nil})
	}
	if r.Method==post && r.URL.Path=="/api/standalone-auth" {
		if !sameOrigin(r) {apiError(w,403,"Forbidden cross-origin request");return false}
		r.Body=http.MaxBytesReader(w,r.Body,16<<10)
		if r.ParseForm()==nil && SecureEqual(r.PostForm.Get("token"),token) {
			setCookie();http.Redirect(w,r,"/",http.StatusSeeOther);return false
		}
		login(w,s.language(r),true);return false
	}
	auth:=r.Header.Get("Authorization")
	if SecureEqual(r.Header.Get("X-Usage-Monitor-Token"),token) ||
		len(auth)>7 && strings.EqualFold(auth[:7],"Bearer ") && SecureEqual(strings.TrimSpace(auth[7:]),token) {return true}
	if r.Method==post && !sameOrigin(r) {apiError(w,403,"Forbidden cross-origin request");return false}
	if c,err:=r.Cookie(cookieName);err==nil && SecureEqual(c.Value,cookie) {return true}
	page:=r.URL.Path=="/" || r.URL.Path=="/index.html"
	if (r.Method==get || r.Method==http.MethodHead) && SecureEqual(r.URL.Query().Get("token"),token) {
		if page && r.Method==get {
			setCookie()
			q:=r.URL.Query();q.Del("token");target:="/";if query:=q.Encode();query!="" {target+="?"+query}
			w.Header().Set("Referrer-Policy","no-referrer")
			http.Redirect(w,r,target,http.StatusFound);return false
		}
		return true
	}
	if page && r.Method==get {login(w,s.language(r),false);return false}
	apiError(w,401,"Unauthorized: valid access token required")
	return false
}

func login(w http.ResponseWriter,locale string,bad bool) {
	w.Header().Set("Content-Type","text/html; charset=utf-8")
	w.WriteHeader(401)
	lang,title,label,submit,problem:="en","Usage Monitor","Access token","Sign in","Invalid access token."
	if locale=="vi-VN" {
		lang,title,label,submit,problem="vi-VN","Giám sát Dung lượng &amp; Tốc độ","Mã truy cập","Xác minh &amp; Mở trình giám sát",
			"Mã truy cập không hợp lệ. Vui lòng kiểm tra và nhập lại."
	}
	msg:="";if bad {msg="<p>"+problem+"</p>"}
	_,_ = io.WriteString(w,`<!doctype html><html lang="`+lang+`"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>`+title+`</title><style>:root{color-scheme:light dark;font:16px system-ui}main{max-width:28rem;margin:15vh auto}input,button{font:inherit;padding:.5rem}</style>
<main><h1>`+title+`</h1>`+msg+`<form action="/api/standalone-auth" method="post"><label>`+label+`<br><input type="password" required name="token" autocomplete="current-password"></label> <button>`+submit+`</button></form></main></html>`)
}

type Server struct { *http.Server; Addr net.Addr }

func Listen(host string,port int,h http.Handler) (*Server,error) {
	listener,err:=net.Listen("tcp",net.JoinHostPort(host,strconv.Itoa(port)))
	if err!=nil {return nil,err}
	netHTTP:=&http.Server{Handler:h,ReadHeaderTimeout:5*time.Second,ReadTimeout:20*time.Second,IdleTimeout:45*time.Second,MaxHeaderBytes:32<<10}
	go func(){_ = netHTTP.Serve(listener)}()
	return &Server{netHTTP,listener.Addr()},nil
}

func (s *Server) Stop() {
	ctx,cancel:=context.WithTimeout(context.Background(),1800*time.Millisecond);defer cancel()
	if s.Shutdown(ctx)!=nil {_ = s.Close()}
}
