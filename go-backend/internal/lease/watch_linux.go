package lease

import (
	"context"
	"time"

	"golang.org/x/sys/unix"
)

type Watcher struct {
	fd int
	wake [2]int
}

func Watch(dir string) (*Watcher,error) {
	fd,err:=unix.InotifyInit1(unix.IN_CLOEXEC|unix.IN_NONBLOCK)
	if err!=nil {return nil,err}
	w:=&Watcher{fd:fd}
	if _,err=unix.InotifyAddWatch(fd,dir,unix.IN_MOVED_TO|unix.IN_MOVED_FROM|unix.IN_DELETE|unix.IN_CLOSE_WRITE|unix.IN_DELETE_SELF|unix.IN_MOVE_SELF);err==nil {
		err=unix.Pipe2(w.wake[:],unix.O_NONBLOCK|unix.O_CLOEXEC)
	}
	if err!=nil {unix.Close(fd);return nil,err}
	return w,nil
}

func (w *Watcher) Close() {unix.Close(w.fd);unix.Close(w.wake[0]);unix.Close(w.wake[1])}

func (w *Watcher) Wait(ctx context.Context, expiry time.Time) error {
	done:=make(chan struct{})
	stop:=context.AfterFunc(ctx,func(){_,_=unix.Write(w.wake[1],[]byte{1});close(done)})
	defer func(){if !stop(){<-done}}()
	fds:=[]unix.PollFd{{Fd:int32(w.fd),Events:unix.POLLIN},{Fd:int32(w.wake[0]),Events:unix.POLLIN}}
	for {
		ms:=-1
		if !expiry.IsZero() {ms=int(max(0,time.Until(expiry).Milliseconds()+1))}
		if _,err:=unix.Poll(fds,ms);err!=nil {
			if err==unix.EINTR {continue}
			return err
		}
		if fds[0].Revents!=0 {var b [4096]byte; _,_=unix.Read(w.fd,b[:])}
		return ctx.Err()
	}
}
