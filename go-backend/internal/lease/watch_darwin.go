package lease

import (
	"context"
	"time"

	"golang.org/x/sys/unix"
)

type Watcher struct { q, dir int; wake [2]int }

func Watch(dir string) (*Watcher,error) {
	fd,err:=unix.Open(dir,unix.O_EVTONLY|unix.O_CLOEXEC,0);if err!=nil {return nil,err}
	q,err:=unix.Kqueue();if err!=nil {unix.Close(fd);return nil,err}
	unix.CloseOnExec(q)
	w:=&Watcher{q:q,dir:fd}
	if err=unix.Pipe(w.wake[:]);err!=nil {unix.Close(q);unix.Close(fd);return nil,err}
	unix.CloseOnExec(w.wake[0]);unix.CloseOnExec(w.wake[1])
	ev:=make([]unix.Kevent_t,2)
	unix.SetKevent(&ev[0],fd,unix.EVFILT_VNODE,unix.EV_ADD|unix.EV_CLEAR)
	ev[0].Fflags=unix.NOTE_WRITE|unix.NOTE_DELETE|unix.NOTE_RENAME
	unix.SetKevent(&ev[1],w.wake[0],unix.EVFILT_READ,unix.EV_ADD)
	if _,err=unix.Kevent(q,ev,nil,nil);err!=nil {w.Close();return nil,err}
	return w,nil
}

func (w *Watcher) Close() {unix.Close(w.q);unix.Close(w.dir);unix.Close(w.wake[0]);unix.Close(w.wake[1])}

func (w *Watcher) Wait(ctx context.Context,expiry time.Time) error {
	done:=make(chan struct{})
	stop:=context.AfterFunc(ctx,func(){_,_=unix.Write(w.wake[1],[]byte{1});close(done)})
	defer func(){if !stop(){<-done}}()
	var ev [2]unix.Kevent_t
	for {
		var timeout *unix.Timespec
		if !expiry.IsZero() { t:=unix.NsecToTimespec(max(0,time.Until(expiry).Nanoseconds())); timeout=&t }
		if _,err:=unix.Kevent(w.q,nil,ev[:],timeout);err!=nil {
			if err==unix.EINTR {continue}
			return err
		}
		return ctx.Err()
	}
}
