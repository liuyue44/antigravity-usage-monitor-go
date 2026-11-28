package proc

import (
	"context"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func ps(ctx context.Context,args ...string) []Process {
	ctx,cancel:=context.WithTimeout(ctx,time.Second);defer cancel()
	b,_:=exec.CommandContext(ctx,"ps",args...).Output()
	var out []Process
	for _,line:=range strings.Split(strings.TrimSpace(string(b)),"\n") {
		f:=strings.Fields(line); if len(f)<3 {continue}
		pid,e:=strconv.Atoi(f[0]);if e!=nil {continue}; parent,_:=strconv.Atoi(f[1])
		out=append(out,Process{pid,parent,strings.Join(f[2:]," ")})
	}
	return out
}

func ancestors(ctx context.Context,pid int) []Process {
	out:=ps(ctx,"-ww","-o","pid=,ppid=,command=","-p",strconv.Itoa(pid))
	if len(out)>0 && out[0].Parent>1 {out=append(out,ps(ctx,"-ww","-o","pid=,ppid=,command=","-p",strconv.Itoa(out[0].Parent))...)}
	return out
}

func List(ctx context.Context) []Process {
	out:=ps(ctx,"-Aww","-o","pid=,ppid=,command=")
	keep:=out[:0]
	for _,p:=range out {
		cmd,_,_:=strings.Cut(p.Command," ")
		if candidate(filepath.Base(cmd)) || agy.MatchString(p.Command) || strings.Contains(p.Command,"language_server") {keep=append(keep,p)}
	}
	return keep
}

func Listening(ctx context.Context,pid int) []int {
	ctx,cancel:=context.WithTimeout(ctx,time.Second); defer cancel()
	b,_:=exec.CommandContext(ctx,"lsof","-nP","-a","-p",strconv.Itoa(pid),"-iTCP","-sTCP:LISTEN","-Fn").Output()
	var out []int
	for _,line:=range strings.Split(string(b),"\n") {
		if strings.HasPrefix(line,"n") {if i:=strings.LastIndexByte(line,':');i>=0 {if p,e:=strconv.Atoi(line[i+1:]);e==nil {out=append(out,p)}}}
	}
	return out
}
