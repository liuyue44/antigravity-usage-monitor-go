package proc

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func readPID(pid int) Process {
	dir:=fmt.Sprintf("/proc/%d",pid)
	b,_:=os.ReadFile(dir+"/cmdline")
	st,_:=os.ReadFile(dir+"/stat")
	raw:=string(st); var parent int
	if end:=strings.LastIndexByte(raw,')'); end>=0 {
		f:=strings.Fields(raw[end+1:])
		if len(f)>1 { parent,_=strconv.Atoi(f[1]) }
	}
	return Process{pid,parent,strings.TrimSpace(strings.ReplaceAll(string(b),"\x00"," "))}
}

func ancestors(_ context.Context, pid int) []Process {
	p:=readPID(pid)
	if p.Parent>1 {return []Process{p,readPID(p.Parent)}}
	return []Process{p}
}

func List(ctx context.Context) []Process {
	dirs,_:=os.ReadDir("/proc")
	var out []Process
	for _,d:=range dirs {
		if ctx.Err()!=nil {break}
		p,err:=strconv.Atoi(d.Name()); if err!=nil {continue}
		name,_:=os.ReadFile("/proc/"+d.Name()+"/comm")
		n:=strings.TrimSpace(string(name))
		if candidate(n) || strings.HasPrefix(n,"language_server") || strings.HasPrefix(n,"antigravity-cli") {out=append(out,readPID(p))}
	}
	return out
}

func Listening(_ context.Context, pid int) []int {
	dir:=fmt.Sprintf("/proc/%d/fd",pid)
	files,_:=os.ReadDir(dir)
	inodes:=make(map[string]bool)
	for _,f:=range files {
		s,_:=os.Readlink(filepath.Join(dir,f.Name()))
		if strings.HasPrefix(s,"socket:[") && strings.HasSuffix(s,"]") {inodes[s[8:len(s)-1]]=true}
	}
	var out []int
	if len(inodes)==0 {return out}
	for _,file:=range []string{"/proc/net/tcp","/proc/net/tcp6"} {
		b,_:=os.ReadFile(file)
		for _,line:=range strings.Split(string(b),"\n") {
			f:=strings.Fields(line)
			if len(f)<10 || f[3]!="0A" || !inodes[f[9]] {continue}
			_,port,_:=strings.Cut(f[1],":")
			if p,err:=strconv.ParseUint(port,16,16);err==nil && p>0 {out=append(out,int(p))}
		}
	}
	return out
}
