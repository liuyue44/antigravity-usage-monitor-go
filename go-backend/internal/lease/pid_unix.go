//go:build linux || darwin

package lease

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func PIDAlive(pid int) bool {
	if pid<=0 {return false}
	err:=unix.Kill(pid,0)
	return err==nil || errors.Is(err,unix.EPERM)
}

func lock(path string) (func(),error) {
	f,err:=os.OpenFile(path,os.O_CREATE|os.O_RDWR,0600);if err!=nil {return nil,err}
	if err=unix.Flock(int(f.Fd()),unix.LOCK_EX);err!=nil {f.Close();return nil,err}
	return func(){_ = f.Close()},nil
}
