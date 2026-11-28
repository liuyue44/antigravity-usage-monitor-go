package bridge

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/nodefallback"
	"usage-monitor/internal/paths"
)

type hostPackStamp struct {
	state, installed time.Time
}

type hostTranslations struct {
	stamp hostPackStamp
	retry time.Time
	lastHeartbeat time.Time
	apply, heartbeat, dispose string
	targets map[string]target
}

func translationStamp(p paths.Paths) hostPackStamp {
	var stamp hostPackStamp
	if st, err := os.Stat(p.File(filepath.Join("host-i18n", "state.json"))); err == nil { stamp.state = st.ModTime() }
	if st, err := os.Stat(p.File(filepath.Join("host-i18n", "installed-meta.json"))); err == nil { stamp.installed = st.ModTime() }
	return stamp
}

func (h *hostTranslations) sync(ctx context.Context, p paths.Paths, boot string, targets []target, overlayEnabled bool) int {
	stamp := translationStamp(p)
	if stamp.state.IsZero() && h.apply == "" { return 0 }
	if stamp != h.stamp && time.Now().After(h.retry) {
		out, err := nodefallback.Internal(ctx, p, "host-i18n-runtime", jsonx.Object{"bootId": boot})
		if err != nil {
			h.retry = time.Now().Add(20*time.Second)
		} else {
			h.stamp, h.retry = stamp, time.Time{}
			h.apply, h.heartbeat, h.dispose = jsonx.Str(out["apply"]), jsonx.Str(out["heartbeat"]), jsonx.Str(out["dispose"])
			if h.apply == "" { h.clear(ctx) } else { h.targets = make(map[string]target) }
		}
	}
	if h.apply == "" { return 0 }
	now := time.Now()
	check := now.Sub(h.lastHeartbeat) >= 10*time.Second
	if check { h.lastHeartbeat = now }
	next := make(map[string]target)
	for _, t := range targets {
		if t.frame && !t.vsCode && !overlayEnabled {
			if _, ok := h.targets[t.WS]; ok { _ = eval(ctx, t, h.dispose, false, nil) }
			continue
		}
		prev, ok := h.targets[t.WS]
		if ok && prev.URL == t.URL {
			if !check { next[t.WS] = t; continue }
			var status struct { Alive bool }
			if eval(ctx,t,h.heartbeat,false,&status)==nil && status.Alive { next[t.WS] = t; continue }
		}
		if eval(ctx, t, h.apply, false, nil) == nil {
			next[t.WS] = t
		}
	}
	h.targets = next
	return len(next)
}

func (h *hostTranslations) clear(ctx context.Context) {
	for _, t := range h.targets { _ = eval(ctx, t, h.dispose, false, nil) }
	h.targets = nil
}
