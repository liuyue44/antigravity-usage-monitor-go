package lease

import (
	"context"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var notifyDLL = windows.NewLazySystemDLL("kernel32.dll")
var firstChange = notifyDLL.NewProc("FindFirstChangeNotificationW")
var nextChange = notifyDLL.NewProc("FindNextChangeNotification")
var closeChange = notifyDLL.NewProc("FindCloseChangeNotification")

type Watcher struct { change, wake windows.Handle }

func Watch(dir string) (*Watcher,error) {
	p,err:=windows.UTF16PtrFromString(dir);if err!=nil{return nil,err}
	h,_,callErr:=firstChange.Call(uintptr(unsafe.Pointer(p)),0,0x11) // FILE_NAME | LAST_WRITE
	if windows.Handle(h)==windows.InvalidHandle {return nil,callErr}
	event,err:=windows.CreateEvent(nil,1,0,nil)
	if err!=nil {closeChange.Call(h);return nil,err}
	return &Watcher{windows.Handle(h),event},nil
}

func (w *Watcher) Close() {closeChange.Call(uintptr(w.change));windows.CloseHandle(w.wake)}

func (w *Watcher) Wait(ctx context.Context,expiry time.Time) error {
	done:=make(chan struct{})
	stop:=context.AfterFunc(ctx,func(){_ = windows.SetEvent(w.wake);close(done)})
	defer func(){if !stop(){<-done}}()
	timeout:=uint32(windows.INFINITE)
	if !expiry.IsZero() {timeout=uint32(max(0,time.Until(expiry).Milliseconds()+1))}
	r,err:=windows.WaitForMultipleObjects([]windows.Handle{w.change,w.wake},false,timeout)
	if err!=nil {return err}
	if r==windows.WAIT_OBJECT_0 {if ok,_,err:=nextChange.Call(uintptr(w.change));ok==0{return err}}
	return ctx.Err()
}
