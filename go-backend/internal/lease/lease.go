// Package lease coordinates a single overlay owner with existing Node hosts.
package lease

import (
	"os"
	"path/filepath"
	"strconv"
	"time"

	"usage-monitor/internal/fsatomic"
	"usage-monitor/internal/jsonx"
)

const (
	File = "window-bridge-lease.json"
	TTL = 45*time.Second
	PeerTTL = 30*time.Second
)

type Peer struct {
	Role string `json:"role"`
	BundleVersion string `json:"bundleVersion"`
	Updated int64 `json:"updatedAtMs"`
}

type State struct {
	PID int `json:"pid"`
	Role string `json:"role"`
	BundleVersion string `json:"bundleVersion"`
	BridgePort int `json:"bridgePort"`
	BridgeToken string `json:"bridgeToken"`
	SyncState string `json:"syncState"`
	AliveCount int `json:"aliveCount"`
	Targets int `json:"targets"`
	HostI18nAppliedCount int `json:"hostI18nAppliedCount"`
	HostTheme jsonx.Object `json:"hostTheme"`
	Updated int64 `json:"updatedAtMs"`
	Peers map[string]Peer `json:"peers"`
}

func Read(path string) State {
	var s State
	_ = fsatomic.ReadJSON(path,&s)
	return s
}

func young(ts, now int64, ttl time.Duration) bool {return ts>0 && ts<=now && now-ts<ttl.Milliseconds()}

func HasFreshSidecarLease(s State,now time.Time) bool {
	return !sidecarDeadline(s,now.UnixMilli(),PIDAlive).IsZero()
}

func HasFreshSidecarLeaseOther(s State,now time.Time,excludePID int) bool {
	return !sidecarDeadline(s,now.UnixMilli(),func(pid int)bool {return pid!=excludePID && PIDAlive(pid)}).IsZero()
}

func SidecarDeadline(s State,now time.Time) time.Time {
	return sidecarDeadline(s,now.UnixMilli(),PIDAlive)
}

func sidecarDeadline(s State, now int64, alive func(int)bool) time.Time {
	latest:=int64(0)
	role:=s.Role
	if role=="" {role=s.Peers[strconv.Itoa(s.PID)].Role}
	if role=="sidecar" && young(s.Updated,now,TTL) && alive(s.PID) {latest=s.Updated+TTL.Milliseconds()}
	for p,v:=range s.Peers {
		if v.Role!="sidecar" || !young(v.Updated,now,PeerTTL) {continue}
		pid,err:=strconv.Atoi(p)
		if err==nil && alive(pid) {latest=max(latest,v.Updated+PeerTTL.Milliseconds())}
	}
	if latest==0 {return time.Time{}}
	return time.UnixMilli(latest)
}

type Owner struct { Path, Role, Version string }

// Claim advertises a waiting sidecar before a daemon yields. Only the actual
// owner publishes a bridge endpoint. No write is needed for unchanged renewals
// within half of the lease lifetime.
func (o Owner) Claim(desired State, now time.Time) (bool,error) {
	if err:=os.MkdirAll(filepath.Dir(o.Path),0700);err!=nil {return false,err}
	unlock,err:=lock(o.Path+".lock")
	if err!=nil {return false,err};defer unlock()
	pid:=os.Getpid();self:=strconv.Itoa(pid);ts:=now.UnixMilli()
	cur:=Read(o.Path)
	if cur.Peers==nil {cur.Peers=make(map[string]Peer)}
	if o.Role!="sidecar" && HasFreshSidecarLease(cur,now) {return false,nil}
	if cur.PID!=pid && young(cur.Updated,ts,TTL) && PIDAlive(cur.PID) {
		if o.Role=="sidecar" && cur.Role!="sidecar" && !young(cur.Peers[self].Updated,ts,PeerTTL/2) {
			cur.Peers[self]=Peer{o.Role,o.Version,ts};return false,fsatomic.WriteJSON(o.Path,cur)
		}
		return false,nil
	}
	if cur.PID==pid && cur.Role==o.Role && cur.BundleVersion==o.Version &&
		cur.BridgePort==desired.BridgePort && cur.BridgeToken==desired.BridgeToken &&
		cur.SyncState==desired.SyncState && cur.AliveCount==desired.AliveCount && cur.Targets==desired.Targets &&
		cur.HostI18nAppliedCount==desired.HostI18nAppliedCount && young(cur.Updated,ts,TTL/2) {
		return true,nil
	}
	peers:=map[string]Peer{self:{o.Role,o.Version,ts}}
	for p,v:=range cur.Peers {
		if p==self || len(peers)>=32 || !young(v.Updated,ts,PeerTTL) {continue}
		if other,e:=strconv.Atoi(p);e==nil && PIDAlive(other) {peers[p]=v}
	}
	desired.PID,desired.Role,desired.BundleVersion,desired.Updated,desired.Peers=pid,o.Role,o.Version,ts,peers
	return true,fsatomic.WriteJSON(o.Path,desired)
}

func (o Owner) Release() error {
	unlock,err:=lock(o.Path+".lock");if err!=nil {return err};defer unlock()
	cur:=Read(o.Path)
	pid:=os.Getpid()
	delete(cur.Peers,strconv.Itoa(pid))
	if cur.PID==pid {cur.PID,cur.Role,cur.Updated,cur.BridgePort,cur.BridgeToken=0,"",0,0,""}
	if cur.PID==0 && len(cur.Peers)==0 {
		err:=os.Remove(o.Path); if os.IsNotExist(err) {return nil};return err
	}
	return fsatomic.WriteJSONIfChanged(o.Path,cur)
}
