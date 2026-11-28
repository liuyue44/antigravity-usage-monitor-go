// Package fsatomic writes shared plugin state without exposing partially written files.
package fsatomic

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

func Write(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil { return err }
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil { return err }
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil { return err }
	return replace(f.Name(), path)
}

func ReadJSON(path string, dst any) error {
	b, err := os.ReadFile(path)
	if err != nil { return err }
	return json.Unmarshal(bytes.TrimPrefix(b, []byte{239,187,191}), dst)
}

func WriteJSON(path string, value any) error {
	b, err := json.Marshal(value)
	if err != nil { return err }
	return Write(path, append(b, '\n'))
}

func WriteJSONIfChanged(path string, value any) error {
	b, err := json.Marshal(value)
	if err != nil { return err }
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) { return err }
	if sha256.Sum256(bytes.TrimSpace(old)) == sha256.Sum256(b) { return nil }
	return Write(path, append(b, '\n'))
}
