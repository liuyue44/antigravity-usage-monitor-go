package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"

	"usage-monitor/internal/bridge"
	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/ls"
	"usage-monitor/internal/mcp"
	"usage-monitor/internal/paths"
	"usage-monitor/internal/proc"
	"usage-monitor/internal/settings"
	"usage-monitor/internal/statusline"
	"usage-monitor/internal/telemetry"
	"usage-monitor/internal/web"
)

func main() {
	ctx,cancel:=signal.NotifyContext(context.Background(),os.Interrupt,syscall.SIGTERM)
	defer cancel()
	if err:=run(ctx,os.Args[1:]);err!=nil {
		fmt.Fprintf(os.Stderr,"[usage-monitor] %s\n",err)
		os.Exit(1)
	}
}

const usage="Usage: usage-monitor <serve-sidecar|serve-mcp|standalone|statusline> [options]"

func service(p paths.Paths) *web.Service {
	if _, set := os.LookupEnv("GOGC"); !set {
		debug.SetGCPercent(50)
	}
	if _, set := os.LookupEnv("GOMEMLIMIT"); !set {
		debug.SetMemoryLimit(24 << 20)
	}
	store:=&settings.Store{Paths:p}
	lsClient:=ls.New(os.Getenv("ANTIGRAVITY_LS_ADDRESS"),
		jsonx.First(os.Getenv("ANTIGRAVITY_CSRF_TOKEN"),os.Getenv("ANTIGRAVITY_SERVER_CSRF_TOKEN")),p.Daemons)
	return web.New(p,store,telemetry.New(p,store,lsClient))
}

func run(ctx context.Context,args []string) error {
	if len(args)==0 || args[0]=="--help" || args[0]=="-h" {
		fmt.Fprintln(os.Stdout,usage);return nil
	}
	switch args[0] {
	case "serve-sidecar":
		portText:=strings.TrimSpace(os.Getenv("ANTIGRAVITY_SIDECAR_WEB_PORT"))
		port,err:=strconv.Atoi(portText)
		if err!=nil || port<0 || port>65535 {return errors.New("invalid ANTIGRAVITY_SIDECAR_WEB_PORT")}
		svc:=service(paths.Resolve())
		defer svc.Telemetry.Close()
		window:=bridge.New(svc,"sidecar")
		srv,err:=web.Listen("127.0.0.1",port,svc.Handler(web.Sidecar,os.Getenv("ANTIGRAVITY_SIDECAR_UI_TOKEN")))
		if err!=nil {return err}
		defer srv.Stop()
		fmt.Fprintf(os.Stdout,"[sidecar] listening on %s\n",srv.Addr)
		window.Run(ctx)
		// The SDK listener stays available if its optional window bridge cannot start.
		<-ctx.Done()
		return nil
	case "serve-mcp":
		return runMCP(ctx,paths.Resolve())
	case "standalone":
		return standalone(ctx,args[1:])
	case "statusline":
		return statusline.Run(ctx,paths.Resolve(),args[1:],os.Stdin,os.Stdout,os.Stderr)
	default:
		return fmt.Errorf("unknown command %q; %s",args[0],usage)
	}
}

func runMCP(ctx context.Context,p paths.Paths) error {
	ctx,cancel:=context.WithCancel(ctx)
	defer cancel()
	done:=make(chan struct{})
	go func(){
		defer close(done)
		if proc.SkipBridge(ctx) || ctx.Err()!=nil {return}
		svc:=service(p)
		defer svc.Telemetry.Close()
		bridge.New(svc,"daemon").Run(ctx)
	}()
	stdio:=make(chan error,1)
	go func(){stdio<-mcp.Serve(os.Stdin,os.Stdout,p.Version())}()
	var err error
	select {
	case err=<-stdio:
	case <-ctx.Done():
	}
	cancel()
	<-done
	return err
}

func standalone(ctx context.Context,args []string) error {
	command:=flag.NewFlagSet("standalone",flag.ContinueOnError)
	command.SetOutput(os.Stdout)
	host:=command.String("host",jsonx.First(os.Getenv("USAGE_MONITOR_STANDALONE_HOST"),"127.0.0.1"),"bind address")
	port:=command.Int("port",8787,"listen port")
	token:=command.String("token","","access token (required for non-loopback)")
	type override struct {flag,env string; value *string}
	options:=[]override{
		{flag:"data-dir",env:"USAGE_MONITOR_DATA_DIR"},
		{flag:"app-data-dir",env:"USAGE_MONITOR_APP_DATA_DIR"},
		{flag:"gemini-dir",env:"ANTIGRAVITY_GEMINI_DIR"},
		{flag:"ls-addr",env:"ANTIGRAVITY_LS_ADDRESS"},
		{flag:"csrf-token",env:"ANTIGRAVITY_CSRF_TOKEN"},
	}
	for i:=range options {x:=&options[i];x.value=command.String(x.flag,"","override "+x.env)}
	command.Usage=func(){
		fmt.Fprintln(command.Output(),"Usage: usage-monitor standalone [options]\nDefault bind is loopback. For remote access use ssh -L 8787:127.0.0.1:8787 <host>.")
		command.PrintDefaults()
	}
	if err:=command.Parse(args);err!=nil {if errors.Is(err,flag.ErrHelp){return nil};return err}
	if command.NArg()!=0 {return fmt.Errorf("unexpected argument %q",command.Arg(0))}
	explicitPort,explicitToken:=false,false
	command.Visit(func(f *flag.Flag){switch f.Name {case "port":explicitPort=true;case "token":explicitToken=true}})
	if x:=strings.TrimSpace(os.Getenv("USAGE_MONITOR_STANDALONE_PORT"));!explicitPort && x!="" {
		v,err:=strconv.Atoi(x);if err!=nil{return errors.New("invalid USAGE_MONITOR_STANDALONE_PORT")};*port=v
	}
	if *port<0 || *port>65535 {return errors.New("port must be in 0..65535")}
	*host=jsonx.First(strings.TrimSpace(*host),"127.0.0.1")
	if !explicitToken {*token=os.Getenv("USAGE_MONITOR_STANDALONE_TOKEN")}
	*token=strings.TrimSpace(*token)
	if !web.Loopback(*host) && *token=="" {return errors.New("non-loopback standalone bind requires --token or USAGE_MONITOR_STANDALONE_TOKEN")}
	for _,x:=range options {if v:=strings.TrimSpace(*x.value);v!="" {if err:=os.Setenv(x.env,v);err!=nil{return err}}}
	p:=paths.Resolve()
	svc:=service(p)
	defer svc.Telemetry.Close()
	srv,err:=web.Listen(strings.Trim(*host,"[]"),*port,svc.Handler(web.Standalone,*token))
	if err!=nil {return err}
	defer srv.Stop()
	fmt.Fprintf(os.Stdout,"[usage-monitor] Standalone Web UI listening at http://%s\n",srv.Addr)
	if *token=="" {fmt.Fprintln(os.Stdout,"[usage-monitor] Security mode: loopback-only (use ssh -L for remote access)")} else {
		fmt.Fprintln(os.Stdout,"[usage-monitor] Security mode: token required")
	}
	fmt.Fprintf(os.Stdout,"[usage-monitor] Data directory: %s\n",p.Data)
	<-ctx.Done()
	return nil
}
