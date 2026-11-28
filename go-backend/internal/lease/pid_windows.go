package lease

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func PIDAlive(pid int) bool {
	if pid<=0 {return false}
	h,err:=windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION,false,uint32(pid))
	if err!=nil {return errors.Is(err,windows.ERROR_ACCESS_DENIED)}
	defer windows.CloseHandle(h)
	var code uint32
	return windows.GetExitCodeProcess(h,&code)==nil && code==259 // STILL_ACTIVE
}

func lock(path string) (func(),error) {
	f,err:=os.OpenFile(path,os.O_CREATE|os.O_RDWR,0600);if err!=nil {return nil,err}
	var o windows.Overlapped
	if err=windows.LockFileEx(windows.Handle(f.Fd()),windows.LOCKFILE_EXCLUSIVE_LOCK,0,1,0,&o);err!=nil {f.Close();return nil,err}
	return func(){_ = windows.UnlockFileEx(windows.Handle(f.Fd()),0,1,0,&o);_ = f.Close()},nil
}
