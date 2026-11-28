package settings

import (
	"slices"
	"strings"

	"usage-monitor/internal/jsonx"
)

func metricKey(s string) string {
	if s == "cost" {
		return "step_cost"
	}
	return s
}

func metricStyle(v any) string {
	switch lower(v) {
	case "large", "sparkline", "trend":
		return "large"
	case "hybrid", "mixed", "mix":
		return "hybrid"
	default:
		return "medium"
	}
}

func metricSize(v any) string {
	switch lower(v) {
	case "tall", "large", "lg", "2x2", "hero":
		return "tall"
	case "narrow", "col", "slim", "vertical", "1x2":
		return "narrow"
	case "wide", "2x1", "trend", "half":
		return "wide"
	case "third", "md", "medium_trend", "1/3", "3up", "1.33x1", "1.333x1", "tri":
		return "third"
	default:
		return "sm"
	}
}

func metricTextMode(v any) string {
	switch lower(v) {
	case "both", "all", "full":
		return "both"
	case "sub", "sub_only", "subtitle", "meta":
		return "sub"
	case "none", "minimal", "value", "value_only":
		return "none"
	default:
		return "title"
	}
}

func normalizeMetricLayout(in, out Values, section string) {
	listKey := section + "Metrics"
	styleKey := section + "MetricStyle"
	rowsKey := section + "MetricRows"
	sizeKey := section + "MetricSizes"
	textKey := section + "MetricTextMode"

	keys := list(in[listKey])
	if _, explicit := in[listKey]; section == "hover" && !explicit {
		if legacy := list(in["hoverLargeMetrics"]); legacy != nil {
			keys = append(slices.Clone(legacy), metrics[:4]...)
		}
	}
	if keys == nil {
		keys = out[listKey].([]string)
	} else {
		keys = selectList(keys, metrics, 8, metricKey)
		if len(keys) == 0 {
			keys = []string{"tps"}
		}
	}

	_, hasRows := in[rowsKey]
	_, hasSizes := in[sizeKey]
	rows, sizes := 1, Values{}
	if hasRows || hasSizes {
		rawRows := in[rowsKey]
		_, stringRows := rawRows.(string)
		if !stringRows && jsonx.Num(rawRows) == 2 || slices.Contains([]string{"2", "two", "double"}, lower(rawRows)) {
			rows = 2
		}
		for k, v := range jsonx.Obj(in[sizeKey]) {
			k = metricKey(strings.TrimSpace(k))
			if size := metricSize(v); size != "sm" && slices.Contains(metrics, k) {
				sizes[k] = size
			}
		}
	} else {
		switch metricStyle(in[styleKey]) {
		case "large":
			for _, k := range keys {
				sizes[k] = "third"
			}
		case "hybrid":
			rows, sizes[keys[0]] = 2, "tall"
			if len(keys) == 3 {
				sizes[keys[1]], sizes[keys[2]] = "wide", "wide"
			}
		}
	}

	style := "hybrid"
	if rows == 1 {
		small, trend := true, true
		for i, k := range keys {
			size := metricSize(sizes[k])
			small = small && (size == "sm" || size == "narrow")
			if i < 3 {
				trend = trend && (size == "third" || size == "wide" || size == "tall")
			}
		}
		if small {
			style = "medium"
		} else if trend {
			style = "large"
		}
	}
	out[listKey], out[styleKey], out[rowsKey], out[sizeKey], out[textKey] = keys, style, rows, sizes, metricTextMode(in[textKey])
}
