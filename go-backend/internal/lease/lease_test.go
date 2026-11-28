package lease

import (
	"os"
	"strconv"
	"testing"
	"time"
)

func TestFreshSidecarLeaseArbitration(t *testing.T) {
	now:=time.Unix(1000,0)
	pid:=os.Getpid()
	key:=strconv.Itoa(pid)
	transient:=now.Add(-10*time.Second).UnixMilli()
	for _,tc:=range []struct{
		name string
		s State
		want bool
	}{
		{"sidecar owner",State{PID:pid,Role:"sidecar",Updated:transient},true},
		{"legacy role comes from peer",State{PID:pid,Updated:transient,Peers:map[string]Peer{key:{Role:"sidecar"}}},true},
		{"daemon owner",State{PID:pid,Role:"daemon",Updated:transient},false},
		{"daemon must yield to joining sidecar",State{Role:"daemon",Peers:map[string]Peer{key:{Role:"sidecar",Updated:transient}}},true},
		{"expired peer",State{Peers:map[string]Peer{key:{Role:"sidecar",Updated:now.Add(-PeerTTL).UnixMilli()}}},false},
		{"expired owner",State{PID:pid,Role:"sidecar",Updated:now.Add(-TTL).UnixMilli()},false},
		{"future record",State{PID:pid,Role:"sidecar",Updated:now.Add(time.Second).UnixMilli()},false},
		{"missing pid",State{Role:"sidecar",Updated:transient},false},
	} {
		t.Run(tc.name,func(t *testing.T){if got:=HasFreshSidecarLease(tc.s,now);got!=tc.want {t.Fatalf("fresh=%v want %v",got,tc.want)}})
	}
}
