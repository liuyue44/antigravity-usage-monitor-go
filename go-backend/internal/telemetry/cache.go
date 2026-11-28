package telemetry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/ledger"
	"usage-monitor/internal/settings"
)

type cacheSlot[K comparable, V any] struct {
	key K
	value V
}

// The Builder mutex owns these small caches and their immutable payloads.
type recentCache[K comparable, V any] []cacheSlot[K,V]

func (c *recentCache[K,V]) get(key K) (V, bool) {
	for i, entry := range *c {
		if entry.key == key {
			copy((*c)[1:i+1], (*c)[:i])
			(*c)[0] = entry
			return entry.value, true
		}
	}
	var zero V
	return zero, false
}

func (c *recentCache[K,V]) add(key K, value V, limit int) {
	if len(*c) < limit {
		*c = append(*c, cacheSlot[K,V]{})
	}
	copy((*c)[1:], *c)
	(*c)[0] = cacheSlot[K,V]{key, value}
}

type usageKey struct {
	rev, minute, start, end int64
	account, active, rangeKey, pool, catalog string
	models, history, quota [32]byte
	presets bool
}

type familyKey struct {
	rev int64
	active, account, catalog string
	models, metadata, context [32]byte
	includeSteps, display bool
}

type familySnapshot struct {
	value obj
	model model
	stepRev string
}

type poolUsage map[string][2]totals

type usageSnapshot struct {
	result consumptionResult
	pools poolUsage
}

type sessionSnapshot struct {
	value, presets obj
}

func digest(value any) [32]byte {
	encoded, _ := json.Marshal(value)
	return sha256.Sum256(encoded)
}

func modelStamp(r *resolver) [32]byte {
	config := make(map[string][2]string, len(r.config))
	for id, v := range r.config {
		config[id] = [2]string{jsonx.Str(v["modelId"]), jsonx.Str(v["label"])}
	}
	return digest(config)
}

func historyStamp(index map[string]ledger.Summary, roots map[string]string) [32]byte {
	type metadata struct {
		ID, Root, Title, Account, Source, Workspace string
		Created int64
		Archived bool
	}
	values := make(map[string]metadata, len(index))
	for id, c := range index {
		created := c.Created
		if created == 0 { created = c.Modified }
		values[id] = metadata{c.ID, roots[id], c.Title, c.Account, c.Source, c.Workspace, created, c.Archived}
	}
	return digest(values)
}

func quotaStamp(q quotaState, now int64) [32]byte {
	type windowStamp struct { Reset string; Active bool }
	windows := make(map[string][2]*windowStamp, len(q.pools))
	stamp := func(w *quotaWindow) *windowStamp {
		if w == nil { return nil }
		return &windowStamp{w.reset, jsonx.Millis(w.reset) > now}
	}
	for key, p := range q.pools {
		windows[key] = [2]*windowStamp{stamp(p.hours), stamp(p.weekly)}
	}
	return digest([]any{windows, q.models})
}

func copyPoolUsage(q quotaState) poolUsage {
	out := make(poolUsage, len(q.pools))
	for k,p := range q.pools {
		out[k] = [2]totals{p.useHours, p.useWeekly}
	}
	return out
}

func (s poolUsage) restore(q quotaState) {
	for k,p := range q.pools {
		t := s[k]
		p.useHours, p.useWeekly = t[0], t[1]
	}
}

func (b *Builder) cachedConsumption(ctx context.Context, key usageKey, index map[string]ledger.Summary, roots map[string]string,
	opt Options, q quotaState, pool *quotaPool, r *resolver, now time.Time) (consumptionResult, error) {
	entry, hit := b.usageCache.get(key)
	if hit {
		entry.pools.restore(q)
	} else {
		result, err := computeConsumption(ctx, b.store, index, roots, key.active, key.account, opt, q, pool, r, now, key.rev)
		if err != nil { return consumptionResult{}, err }
		entry = usageSnapshot{result, copyPoolUsage(q)}
		b.usageCache = slices.DeleteFunc(b.usageCache, func(e cacheSlot[usageKey,usageSnapshot]) bool {
			return e.key.minute != key.minute || key.presets && e.key.presets
		})
		b.usageCache.add(key, entry, 4)
	}
	b.poolUse, b.poolUseAccount, b.poolUseWindows = entry.pools, key.account, key.quota
	b.poolWeek = jsonx.Obj(jsonx.Obj(jsonx.Obj(entry.result.value["presets"])["week"])["account"])
	// Only clone the branch carried by this scope.
	if key.presets {
		return consumptionResult{ranges: cloneObject(entry.result.ranges)}, nil
	}
	return consumptionResult{value: cloneObject(entry.result.value), models: cloneObjects(entry.result.models)}, nil
}

func (b *Builder) cachedSession(ctx context.Context, key usageKey, index map[string]ledger.Summary, roots map[string]string,
	opt Options, q quotaState, pool *quotaPool, r *resolver, now time.Time) (obj, obj, error) {
	entry, hit := b.sessionCache.get(key)
	if !hit {
		value, presets, err := computeSession(ctx, b.store, index, roots, key.active, key.account, opt, q, pool, r, now)
		if err != nil { return nil, nil, err }
		entry = sessionSnapshot{value, presets}
		b.sessionCache.add(key, entry, 2)
	}
	return cloneObject(entry.value), cloneObject(entry.presets), nil
}

func (b *Builder) cachedConversation(ctx context.Context, key familyKey, index map[string]ledger.Summary, roots map[string]string,
	r *resolver, cfg settings.Values) (familySnapshot, error) {
	members := make(map[string]ledger.Summary)
	for id, root := range roots {
		if root == key.active {
			c := index[id]
			c.File, c.Transcript, c.Signature = "", "", ""
			members[id] = c
		}
	}
	key.metadata = digest(members)
	key.context = digest([]any{cfg["contextAgentMode"], cfg["contextWindowRiskAccepted"], cfg["contextWindowMainEnabled"], cfg["modelContextWindows"]})
	if entry, hit := b.familyCache.get(key); hit { return entry, nil }

	value, m, err := b.activeConversation(ctx, index, roots, key.active, r, cfg, key.includeSteps, key.display)
	if err != nil { return familySnapshot{}, err }
	entry := familySnapshot{value: value, model: m}
	if key.display && key.includeSteps {
		entry.stepRev = displayRevision(value, key.account)
	}
	b.familyCache.add(key, entry, 2)
	return entry, nil
}

func (b *Builder) resetCaches() {
	b.usageCache, b.sessionCache, b.familyCache = nil, nil, nil
}

func (s familySnapshot) copyTo(v obj, o Options) {
	source := s.value
	if o.Details == "display" && o.HasStepRevision && s.stepRev != "" {
		unchanged := s.stepRev == o.StepRevision
		v["stepRevision"], v["stepsUnchanged"] = s.stepRev, unchanged
		if unchanged {
			source = maps.Clone(source)
			delete(source, "recentSteps")
			agents := slices.Clone(source["agents"].([]obj))
			for i, a := range agents {
				a = maps.Clone(a)
				delete(a, "recentSteps")
				agents[i] = a
			}
			source["agents"] = agents
		}
	}
	v["activeConversation"] = cloneObject(source)
}

func displayRevision(a obj, account string) string {
	parts := []any{a["cascadeId"], strings.ToLower(account), a["recentSteps"]}
	agents, _ := a["agents"].([]obj)
	for _, agent := range agents {
		parts = append(parts, agent["cascadeId"], agent["recentSteps"])
	}
	h := digest(parts)
	return hex.EncodeToString(h[:12])
}

func cloneObject(v obj) obj {
	out := maps.Clone(v)
	for k, value := range out { out[k] = cloneValue(value) }
	return out
}

func cloneObjects(v []obj) []obj {
	out := slices.Clone(v)
	for i, value := range out { out[i] = cloneObject(value) }
	return out
}

func cloneValue(value any) any {
	switch v := value.(type) {
	case obj: return cloneObject(v)
	case []obj: return cloneObjects(v)
	case []any:
		out := slices.Clone(v)
		for i, x := range out { out[i] = cloneValue(x) }
		return out
	case []string: return slices.Clone(v)
	case map[string]int: return maps.Clone(v)
	case *float64:
		if v != nil { n := *v; return &n }
	}
	return value
}
