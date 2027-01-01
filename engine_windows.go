package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
)

//go:embed engine/engine.zip
var engineZip []byte

func engineExe(dir string) (string, error) {
	sum := sha256.Sum256(engineZip)
	dst := filepath.Join(dir, "engine-"+hex.EncodeToString(sum[:6]))
	exe := filepath.Join(dst, "llama-server.exe")
	z, err := zip.NewReader(bytes.NewReader(engineZip), int64(len(engineZip)))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return "", err
	}
	for _, f := range z.File {
		p := filepath.Join(dst, filepath.Base(f.Name))
		if i, err := os.Stat(p); err == nil && uint64(i.Size()) == f.UncompressedSize64 {
			continue
		}
		r, err := f.Open()
		if err != nil {
			return "", err
		}
		b, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(p+".tmp", b, 0o700); err != nil {
			return "", err
		}
		if err := os.Rename(p+".tmp", p); err != nil {
			return "", err
		}
	}
	old, _ := filepath.Glob(filepath.Join(dir, "engine-*"))
	for _, o := range old {
		if i, err := os.Stat(o); err == nil && i.IsDir() && o != dst {
			os.RemoveAll(o)
		}
	}
	return exe, nil
}
