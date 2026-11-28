package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"usage-monitor/internal/ls"
	"usage-monitor/internal/paths"
	"usage-monitor/internal/settings"
	"usage-monitor/internal/telemetry"
)

func TestSidecarSDKAuthenticationAndPreload(t *testing.T) {
	dir:=t.TempDir()
	p:=paths.Paths{Home:dir,Gemini:filepath.Join(dir,"gemini"),Panel:dir,Data:filepath.Join(dir,"data")}
	store:=&settings.Store{Paths:p}
	b:=telemetry.New(p,store,ls.New("test.invalid","",nil))
	handler:=New(p,store,b).Handler(Sidecar,"secret")
	sdk:=filepath.Join(p.Gemini,"antigravity","lib","node_modules","sidecar_sdk")
	if err:=os.MkdirAll(sdk,0700);err!=nil {t.Fatal(err)}
	if err:=os.WriteFile(filepath.Join(sdk,"preload.js"),[]byte("/* installed sdk */"),0600);err!=nil {t.Fatal(err)}
	for _,tc:=range []struct{method,path,token string;status int;body string}{
		{http.MethodGet,"/preload.js","",200,"installed sdk"},
		{http.MethodHead,"/preload.js","",200,""},
		{http.MethodPost,"/api/settings","",401,"unauthorized"},
		{http.MethodPost,"/api/settings?token=secret","",200,`"language":"en-US"`},
		{http.MethodPost,"/api/settings","secret",200,`"language":"en-US"`},
		{http.MethodPost,"/api/settings?token=secret","wrong",401,"unauthorized"},
	} {
		r:=httptest.NewRequest(tc.method,"http://127.0.0.1:12345"+tc.path,strings.NewReader(`{"language":"en-US"}`))
		if tc.token!="" {r.Header.Set("X-Sidecar-Token",tc.token)}
		w:=httptest.NewRecorder()
		handler.ServeHTTP(w,r)
		if w.Code!=tc.status || !strings.Contains(w.Body.String(),tc.body) {t.Errorf("%s %s: %d %s",tc.method,tc.path,w.Code,w.Body)}
	}
	if err:=os.Remove(filepath.Join(sdk,"preload.js"));err!=nil {t.Fatal(err)}
	r:=httptest.NewRequest(http.MethodGet,"http://127.0.0.1:12345/preload.js",nil)
	w:=httptest.NewRecorder();handler.ServeHTTP(w,r)
	if w.Code!=200 || !strings.Contains(w.Body.String(),"X-Sidecar-Token") {t.Fatalf("fallback: %d %s",w.Code,w.Body)}
}
