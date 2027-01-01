package main

import (
	"context"
	"os"
	"testing"
)

func TestLive(t *testing.T) {
	if os.Getenv("OWNUI_LIVE") == "" {
		t.Skip("needs internet")
	}
	for _, e := range engines {
		p, err := e.get(context.Background(), "Slovakia news today")
		if err != nil {
			t.Logf("%s: %v", e.name, err)
			continue
		}
		h := e.parse(p.doc)
		t.Logf("%s: %d results", e.name, len(h))
		if len(h) > 0 {
			t.Logf("   %+v", h[0])
		} else {
			t.Logf("   page says: %s", clip(p.text(), 300))
		}
	}
	s, err := readPage(context.Background(), "https://github.com/ggml-org/llama.cpp", 16384)
	t.Logf("%v\n%s", err, clip(s, 400))
}
