package paths

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

func manifestVersion(path string) string {
	var m struct { Version string }
	if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &m) == nil && m.Version != "" { return m.Version }
	return "1.4.4"
}

func (p Paths) BundleVersion() string {
	var newest int64
	for _, name := range []string{"app.js", "styles.css", "index.html"} {
		if st, err := os.Stat(filepath.Join(p.Panel, name)); err == nil { newest = max(newest, st.ModTime().UnixMilli()) }
	}
	if newest == 0 { newest = time.Now().UnixMilli() }
	return strconv.FormatInt(newest, 10)
}
