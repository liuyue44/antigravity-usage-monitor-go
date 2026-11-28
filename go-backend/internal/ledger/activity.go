package ledger

import (
	"encoding/json"
	"strings"

	"usage-monitor/internal/jsonx"
)

func decodeToolCall(data []byte) (name string, args []byte) {
	_ = wire(data, func(f wireField) {
		if f.kind != 2 { return }
		switch f.num {
		case 2: name = string(f.b)
		case 3: args = f.b
		}
	})
	return
}

func isStepsTool(name string) bool {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "default_api:") == "update_steps"
}

func toolActivity(name string, args []byte) jsonx.Object {
	if !isStepsTool(name) { return nil }
	return taskProgress(string(args), nil)
}

func rpcTaskProgress(v jsonx.Object) jsonx.Object {
	progress := func(call, fallback jsonx.Object) jsonx.Object {
		fn := jsonx.Obj(call["function"])
		name := jsonx.First(call["name"], call["toolName"], fn["name"])
		if !isStepsTool(name) && (name != "" || fallback == nil) { return nil }
		for _, key := range []string{"args", "arguments", "argumentsJson"} {
			if raw := call[key]; raw != nil { return taskProgress(raw, fallback["steps"]) }
		}
		return taskProgress(fn["arguments"], fallback["steps"])
	}
	meta := jsonx.Obj(v["metadata"])
	if steps := progress(jsonx.Obj(meta["toolCall"]), jsonx.Obj(v["updateSteps"])); steps != nil { return steps }
	calls := jsonx.Arr(jsonx.Obj(v["plannerResponse"])["toolCalls"])
	for i := len(calls)-1; i >= 0; i-- {
		if steps := progress(jsonx.Obj(calls[i]), nil); steps != nil { return steps }
	}
	return nil
}

func parseTaskArgs(v any) any {
	if raw, ok := v.(string); ok {
		var decoded any
		if json.Unmarshal([]byte(raw), &decoded) == nil { return decoded }
	}
	return v
}

func taskProgress(args, fallback any) jsonx.Object {
	m := jsonx.Obj(parseTaskArgs(args))
	raw := m["steps"]
	if raw == nil { raw = m["Steps"] }
	if raw == nil { raw = fallback }
	steps := jsonx.Arr(parseTaskArgs(raw))
	items := make([]jsonx.Object, 0, min(12,len(steps)))
	counts := make(map[string]int, 5)
	titles := make(map[string]string, 4)
	total := 0
	for _, entry := range steps {
		v := jsonx.Obj(entry)
		title := clip(strings.Join(strings.Fields(jsonx.First(v["title"],v["Title"],v["label"],v["name"])), " "), 60)
		if title == "" { continue }
		status := strings.Join(strings.Fields(strings.ReplaceAll(strings.ToLower(jsonx.First(v["status"],v["Status"])), "-", " ")), "_")
		switch status {
		case "done", "completed", "complete": status = "done"
		case "in_progress", "inprogress", "running", "active": status = "in_progress"
		case "failed", "fail", "error": status = "failed"
		case "skipped", "skip": status = "skipped"
		default: status = "pending"
		}
		if counts[status] == 0 || status == "done" || status == "failed" { titles[status] = title }
		counts[status]++
		total++
		if len(items) < 12 { items = append(items, jsonx.Object{"title": title, "status": status}) }
	}
	if total == 0 { return nil }
	return jsonx.Object{"total": total, "done": counts["done"], "inProgress": counts["in_progress"],
		"failed": counts["failed"], "skipped": counts["skipped"], "items": items,
		"currentTitle": jsonx.First(titles["in_progress"],titles["pending"],titles["failed"],titles["done"])}
}
