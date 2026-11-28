package telemetry

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/ledger"
	"usage-monitor/internal/nodefallback"
	"usage-monitor/internal/paths"
	"usage-monitor/internal/settings"
)

type quotaObservation struct {
	safety obj
	err error
}

type quotaHelper struct {
	last [32]byte
	next, holdoff time.Time
	result chan quotaObservation
	cancel context.CancelFunc
	safety obj
}

func safetySources(p paths.Paths, now time.Time) bool {
	config := jsonx.First(os.Getenv("XDG_CONFIG_HOME"),filepath.Join(p.Home,".config"))
	switch runtime.GOOS {
	case "windows":
		config = jsonx.First(os.Getenv("APPDATA"),filepath.Join(p.Home,"AppData","Roaming"))
	case "darwin":
		config = filepath.Join(p.Home,"Library","Application Support")
	}
	if _,err := os.Stat(filepath.Join(config,"Antigravity","logs","language_server.log")); err == nil { return true }
	cli := filepath.Join(p.Gemini,"antigravity-cli")
	if _,err := os.Stat(filepath.Join(cli,"cli.log")); err == nil { return true }
	entries,_ := os.ReadDir(filepath.Join(cli,"log"))
	for _,e := range entries {
		name := strings.ToLower(e.Name())
		if !e.IsDir() && strings.HasPrefix(name,"cli-") && strings.HasSuffix(name,".log") {
			if st,err := e.Info(); err == nil && now.Sub(st.ModTime()) < 7*24*time.Hour { return true }
		}
	}
	return false
}

func (b *Builder) quotaPlanTier() string {
	tier := jsonx.Obj(b.live.user["userTier"])
	plan := jsonx.Obj(jsonx.Obj(b.live.user["planStatus"])["planInfo"])
	raw := strings.ToLower(strings.Join([]string{jsonx.Str(tier["id"]),jsonx.Str(tier["name"]),jsonx.Str(plan["planName"])}," "))
	account := b.account(0)
	switch {
	case strings.Contains(raw,"ultra"):
		if multiplier := jsonx.Str(account["tierMultiplier"]); multiplier != "" { return "ultra-"+multiplier }
		return "ultra"
	case strings.Contains(raw,"pro"): return "pro"
	case strings.Contains(raw,"free") || strings.Contains(raw,"standard"): return "free"
	default: return strings.Join(strings.Fields(raw),"-")
	}
}

// Estimation changes only on new quota observations or cost samples. The
// upstream log scanner and estimator run outside the Go request path.
func (b *Builder) observeQuota(pools []obj, index map[string]ledger.Summary, activePool string, cfg settings.Values, full bool, now time.Time) bool {
	if b.endpointID!="" || b.LS.Address()=="test.invalid" { return false }
	h := &b.quotaHelper
	if h.result != nil {
		select {
		case result := <-h.result:
			h.cancel()
			h.cancel, h.result = nil, nil
			if result.err != nil {
				h.holdoff, h.last = now.Add(time.Minute), [32]byte{}
			} else { h.safety = result.safety }
		default:
		}
	}
	if now.Before(h.holdoff) { return false }
	observation := full && cfg["experimentalQuotaReservation"]!=false && len(pools)>0 && b.live.account!="" &&
		!b.live.quotaAt.IsZero() && b.live.quotaError=="" && b.accountError==""
	if h.result!=nil || now.Before(h.next) { return observation || h.result!=nil }
	h.next = now.Add(12*time.Second)
	sources := safetySources(b.Paths,now)
	runningPoolKeys := []string{}
	unknown := false
	for _,c := range index {
		if c.Running() && !c.BackgroundTaskOnly { unknown = true; break }
	}
	if unknown && activePool!="" { runningPoolKeys = append(runningPoolKeys,activePool) }
	var reservation obj
	if observation {
		reservation = obj{"endpointId":"local","accountScope":b.live.account,"planTier":b.quotaPlanTier(),
			"localScanIncomplete":len(b.rebuild)>0,"runningPoolKeys":runningPoolKeys,"hasUnknownRunningPool":unknown}
	}
	key := digest([]any{reservation,pools})
	if !observation && !sources {
		h.safety = nil
		return false
	}
	if key==h.last && !sources { return observation }
	if sources { h.next = now.Add(30*time.Second) }
	h.last = key
	if observation { reservation["quotaFetchedAtMs"] = b.live.quotaAt.UnixMilli() }
	data := obj{"nowMs":now.UnixMilli(),"reservation":reservation,"pools":cloneObjects(pools)}
	// Encode an absent reservation as null so a capsule-only scan cannot
	// teach the estimator with incomplete accounting.
	ctx,cancel := context.WithCancel(context.Background())
	result := make(chan quotaObservation,1)
	h.cancel,h.result = cancel,result
	go func(){
		v,err := nodefallback.Internal(ctx,b.Paths,"quota-observation",data)
		result <- quotaObservation{jsonx.Obj(v["safetyMonitor"]),err}
	}()
	return observation
}
