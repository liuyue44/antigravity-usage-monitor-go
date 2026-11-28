package proc

import (
	"context"
	"encoding/binary"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

var queryProcess = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtQueryInformationProcess")
var queryTCP = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

func command(pid int) string {
	h,err:=windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION,false,uint32(pid))
	if err!=nil {return ""}
	defer windows.CloseHandle(h)
	var size uint32
	// ProcessCommandLineInformation returns a UNICODE_STRING within the caller's buffer.
	queryProcess.Call(uintptr(h),60,0,0,uintptr(unsafe.Pointer(&size)))
	if size<16 || size>1<<18 {return ""}
	b:=make([]byte,size)
	rc,_,_:=queryProcess.Call(uintptr(h),60,uintptr(unsafe.Pointer(&b[0])),uintptr(size),uintptr(unsafe.Pointer(&size)))
	if rc!=0 {return ""}
	type unicodeString struct { Len, Cap uint16; Buffer *uint16 }
	u:=(*unicodeString)(unsafe.Pointer(&b[0]))
	addr:=uintptr(unsafe.Pointer(u.Buffer)); base:=uintptr(unsafe.Pointer(&b[0]))
	if u.Len==0 || addr<base || addr+uintptr(u.Len)>base+uintptr(len(b)) {return ""}
	s:=windows.UTF16ToString(unsafe.Slice(u.Buffer,int(u.Len)/2))
	runtime.KeepAlive(b)
	return s
}

func entries(visit func(pid,parent int,name string)) {
	h,err:=windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS,0)
	if err!=nil {return}; defer windows.CloseHandle(h)
	var e windows.ProcessEntry32
	e.Size=uint32(unsafe.Sizeof(e))
	for err:=windows.Process32First(h,&e);err==nil;err=windows.Process32Next(h,&e) {
		visit(int(e.ProcessID),int(e.ParentProcessID),windows.UTF16ToString(e.ExeFile[:]))
	}
}

func ancestors(_ context.Context,pid int) []Process {
	all:=make(map[int]Process)
	entries(func(pid,parent int,name string){all[pid]=Process{pid,parent,name}})
	p,ok:=all[pid];if !ok {return nil}
	if s:=command(pid);s!="" {p.Command=s}
	out:=[]Process{p}
	if g,ok:=all[p.Parent];ok {if s:=command(g.PID);s!="" {g.Command=s};out=append(out,g)}
	return out
}

func List(ctx context.Context) []Process {
	var out []Process
	entries(func(pid,parent int,name string){
		if ctx.Err()==nil && candidate(name) {if s:=command(pid);s!="" {out=append(out,Process{pid,parent,s})}}
	})
	return out
}

func Listening(_ context.Context,pid int) []int {
	var out []int
	for _,af:=range []uintptr{2,23} {
		var size uint32
		queryTCP.Call(0,uintptr(unsafe.Pointer(&size)),0,af,3,0) // TCP_TABLE_OWNER_PID_LISTENER
		if size<4 || size>8<<20 {continue}
		b:=make([]byte,size)
		rc,_,_:=queryTCP.Call(uintptr(unsafe.Pointer(&b[0])),uintptr(unsafe.Pointer(&size)),0,af,3,0)
		if rc!=0 {continue}
		width,port:=24,8
		if af==23 {width,port=56,20}
		n:=min(int(binary.LittleEndian.Uint32(b)),(len(b)-4)/width)
		for i:=0;i<n;i++ {
			row:=b[4+i*width:4+(i+1)*width]
			if int(binary.LittleEndian.Uint32(row[width-4:]))==pid {out=append(out,int(binary.BigEndian.Uint16(row[port:])))}
		}
	}
	return out
}
