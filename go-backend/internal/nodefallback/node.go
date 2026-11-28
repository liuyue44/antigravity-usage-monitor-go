// Package nodefallback is the process boundary for infrequent JS management actions.
package nodefallback

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/paths"
)

type Response struct {
	Status int `json:"status"`
	ContentType string `json:"contentType"`
	Headers map[string]string `json:"headers"`
	Body string `json:"body"`
}

var settingActions = []string{"__accountAction","__sessionManagerAction","__bridgeAction","__cliStatusLineAction","__sessionMigrationAction","__hostI18nAction"}

func Required(path string, data jsonx.Object) bool {
	switch path {
	case "/api/accounts","/api/accounts/update","/api/context-window","/api/plugin-update","/api/bridge/relaunch",
		"/api/session-migration/catalog","/api/session-migration/migrate","/api/host-i18n":
		return true
	case "/api/settings":
		for _,k:=range settingActions {if _,ok:=data[k];ok {return true}}
	}
	return strings.HasPrefix(path,"/api/sessions/")
}

func command(ctx context.Context,p paths.Paths, script string,args ...string) *exec.Cmd {
	cmd:=exec.CommandContext(ctx,"node",append([]string{filepath.Join(p.Panel,script)},args...)...)
	cmd.Dir=p.Panel
	cmd.Env=append(os.Environ(),"USAGE_MONITOR_DATA_DIR="+p.Data,"ANTIGRAVITY_GEMINI_DIR="+p.Gemini)
	hide(cmd)
	return cmd
}

func Call(ctx context.Context,p paths.Paths,path,method string,data jsonx.Object) (Response,error) {
	var res Response
	if !Required(path,data) {return res,errors.New("management fallback is unavailable for this route")}
	timeout:=30*time.Second
	if path=="/api/plugin-update" || path=="/api/accounts/update" || path=="/api/session-migration/migrate" || path=="/api/settings" && (data["__sessionMigrationAction"]=="migrate" || data["__accountAction"]!=nil) {timeout=120*time.Second}
	return dispatch(ctx,p,jsonx.Object{"pathname":path,"method":method,"data":data},timeout)
}

// Internal actions are reached by the Go host, never by an HTTP request.
func Internal(ctx context.Context,p paths.Paths,action string,data jsonx.Object) (jsonx.Object,error) {
	res,err:=dispatch(ctx,p,jsonx.Object{"internal":action,"data":data},20*time.Second)
	if err!=nil {return nil,err}
	if res.Status!=200 {return nil,fmt.Errorf("node management action %s: HTTP %d",action,res.Status)}
	var result jsonx.Object
	err=json.Unmarshal([]byte(res.Body),&result)
	return result,err
}

func dispatch(ctx context.Context,p paths.Paths,request jsonx.Object,timeout time.Duration) (Response,error) {
	var res Response
	ctx,cancel:=context.WithTimeout(ctx,timeout);defer cancel()
	in,err:=json.Marshal(request);if err!=nil{return res,err}
	cmd:=command(ctx,p,filepath.Join("backend","one-shot-dispatch.mjs"))
	cmd.Stdin=bytes.NewReader(in)
	cmd.Stderr=os.Stderr
	out,err:=cmd.Output()
	if err!=nil {if ctx.Err()!=nil{return res,ctx.Err()};return res,fmt.Errorf("node management command: %w",err)}
	if err=json.Unmarshal(out,&res);err!=nil{return res,fmt.Errorf("invalid node management response: %w",err)}
	if res.Status<200 || res.Status>599 {return res,errors.New("invalid node management status")}
	return res,nil
}

func StatusLine(ctx context.Context,p paths.Paths,args []string,stdout,stderr io.Writer) error {
	ctx,cancel:=context.WithTimeout(ctx,15*time.Second);defer cancel()
	cmd:=command(ctx,p,"cli-statusline.mjs",args...)
	cmd.Stdout,cmd.Stderr=stdout,stderr
	return cmd.Run()
}
