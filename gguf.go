package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Params struct {
	Context         *int     `json:"context"`
	GPULayers       *int     `json:"gpuLayers"`
	MaxTokens       *int     `json:"maxTokens"`
	Temperature     *float64 `json:"temperature"`
	TopP            *float64 `json:"topP"`
	TopK            *int     `json:"topK"`
	RepeatPenalty   *float64 `json:"repeatPenalty"`
	PresencePenalty *float64 `json:"presencePenalty"`
}

func (p Params) check() error {
	i := func(v *int, lo, hi int) bool { return v == nil || (*v >= lo && *v <= hi) }
	f := func(v *float64, lo, hi float64) bool { return v == nil || (*v >= lo && *v <= hi) }
	if !i(p.Context, 2048, 1<<20) || !i(p.GPULayers, 0, 1000) || !i(p.MaxTokens, 1, 1<<20) || !i(p.TopK, 0, 1000) ||
		!f(p.Temperature, 0, 5) || !f(p.TopP, 0, 1) || !f(p.RepeatPenalty, 0, 5) || !f(p.PresencePenalty, -2, 2) {
		return errors.New("a setting is out of range")
	}
	return nil
}

type ModelInfo struct {
	Arch     string `json:"arch"`
	MaxCtx   int    `json:"maxContext"`
	Layers   int    `json:"layers"`
	Size     int64  `json:"size"`
	KVPerTok int64  `json:"bytesPerToken"`
	sampling map[string]float64
}

func readGGUF(path string) (map[string]any, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	var bad error
	num := func(n int) uint64 {
		b := make([]byte, 8)
		if _, err := io.ReadFull(r, b[:n]); err != nil && bad == nil {
			bad = err
		}
		return binary.LittleEndian.Uint64(b)
	}
	str := func(keep bool) string {
		n := num(8)
		if bad != nil || n > 1<<26 {
			bad = errors.Join(bad, errors.New("bad text length"))
			return ""
		}
		if !keep || n > 1<<16 {
			if _, err := r.Discard(int(n)); err != nil {
				bad = err
			}
			return ""
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(r, b); err != nil {
			bad = err
		}
		return string(b)
	}
	size := map[uint32]int{0: 1, 1: 1, 2: 2, 3: 2, 4: 4, 5: 4, 6: 4, 7: 1, 10: 8, 11: 8, 12: 8}
	scalar := func(t uint32) any {
		v := num(size[t])
		switch t {
		case 1:
			return float64(int8(v))
		case 3:
			return float64(int16(v))
		case 5:
			return float64(int32(v))
		case 6:
			return float64(math.Float32frombits(uint32(v)))
		case 11:
			return float64(int64(v))
		case 12:
			return math.Float64frombits(v)
		}
		return float64(v)
	}
	if uint32(num(4)) != 0x46554747 {
		return nil, errors.New("not a GGUF file")
	}
	if v := num(4); v < 2 || v > 3 {
		return nil, errors.New("unknown GGUF version")
	}
	num(8)
	count := num(8)
	out := map[string]any{}
	for i := uint64(0); i < count && bad == nil; i++ {
		k, t := str(true), uint32(num(4))
		switch {
		case t == 8:
			out[k] = str(true)
		case t == 9:
			et, n := uint32(num(4)), num(8)
			if n > 1<<28 {
				return out, errors.New("bad list length")
			}
			if et == 8 {
				for j := uint64(0); j < n && bad == nil; j++ {
					str(false)
				}
			} else if s := size[et]; s == 0 {
				return out, errors.New("unknown list type")
			} else if n <= 1024 {
				var l []any
				for j := uint64(0); j < n; j++ {
					l = append(l, scalar(et))
				}
				out[k] = l
			} else if _, err := r.Discard(int(n) * s); err != nil {
				bad = err
			}
		case size[t] > 0:
			out[k] = scalar(t)
		default:
			return out, errors.New("unknown value type")
		}
	}
	return out, bad
}

func modelInfo(m map[string]any, size int64) ModelInfo {
	in := ModelInfo{Size: size, sampling: map[string]float64{}}
	in.Arch, _ = m["general.architecture"].(string)
	n := func(k string) float64 { v, _ := m[in.Arch+"."+k].(float64); return v }
	in.MaxCtx, in.Layers = int(n("context_length")), int(n("block_count"))
	heads, embd := n("attention.head_count"), n("embedding_length")
	kv := n("attention.head_count_kv")
	perLayer, _ := m[in.Arch+".attention.head_count_kv"].([]any)
	if kv == 0 {
		kv = heads
	}
	kl, vl := n("attention.key_length"), n("attention.value_length")
	if kl == 0 && heads > 0 {
		kl = embd / heads
	}
	if vl == 0 {
		vl = kl
	}
	total := kv * float64(in.Layers)
	if perLayer != nil {
		total = 0
		for _, v := range perLayer {
			f, _ := v.(float64)
			total += f
		}
	}
	every := n("full_attention_interval")
	if every == 0 && strings.HasPrefix(in.Arch, "qwen35") {
		every = 4
	}
	if every > 1 {
		total /= every
	}
	in.KVPerTok = int64(total * (kl + vl) * 2)
	for _, k := range []string{"temp", "top_p", "top_k", "penalty_repeat"} {
		if v, ok := m["general.sampling."+k].(float64); ok {
			in.sampling[k] = v
		}
	}
	return in
}

type Hardware struct {
	GPU     string `json:"gpu"`
	GPUFree int64  `json:"gpuFree"`
	RAM     int64  `json:"ram"`
}

var deviceRE = regexp.MustCompile(`(?m)^\s+\S+: (.+) \((\d+) MiB, (\d+) MiB free\)`)

func parseDevices(s string) (h Hardware) {
	for _, m := range deviceRE.FindAllStringSubmatch(s, -1) {
		if free, _ := strconv.ParseInt(m[3], 10, 64); free<<20 > h.GPUFree {
			h.GPU, h.GPUFree = m[1], free<<20
		}
	}
	return h
}

func listDevices(c *exec.Cmd, limit time.Duration) string {
	r, err := c.StdoutPipe()
	if err != nil || c.Start() != nil {
		return ""
	}
	parts := make(chan string)
	stop := make(chan struct{})
	go func() {
		defer close(parts)
		b := make([]byte, 4096)
		for {
			n, err := r.Read(b)
			select {
			case parts <- string(b[:n]):
			case <-stop:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	out, wait := "", time.After(limit)
	for done := false; !done; {
		select {
		case p, ok := <-parts:
			if out += p; !ok {
				done = true
			} else if strings.Contains(out, "Available devices:") {
				wait = time.After(300 * time.Millisecond)
			}
		case <-wait:
			done = true
		}
	}
	close(stop)
	c.Process.Kill()
	c.Wait()
	return out
}

func (e *Engine) hardware() Hardware {
	e.hwOnce.Do(func() {
		start := time.Now()
		defer func() { log.Printf("hardware check took %s: %+v", time.Since(start).Round(time.Millisecond), e.hw) }()
		if exe, err := engineExe(e.dir); err == nil && exe != "" {
			e.hw = parseDevices(listDevices(engineCommand(context.Background(), exe, "--list-devices"), 20*time.Second))
		}
		e.hw.RAM = totalRAM()
	})
	return e.hw
}

var contextSteps = []int{4096, 8192, 16384, 32768, 65536, 131072, 262144}

func autoContext(in ModelInfo, hw Hardware) int {
	const gb = 1 << 30
	least, most, room := 16384, 131072, hw.GPUFree*95/100-in.Size-gb
	if hw.GPUFree < 2*gb {
		least, most, room = 4096, 16384, hw.RAM*6/10-in.Size-gb
	}
	best := least
	for _, c := range contextSteps {
		if c > least && c <= most && in.KVPerTok > 0 && int64(c)*in.KVPerTok <= room {
			best = c
		}
	}
	if in.MaxCtx >= 2048 {
		best = min(best, in.MaxCtx)
	}
	return best
}

func autoParams(in ModelInfo, hw Hardware, think string) Params {
	v := map[string]float64{"temp": 0.8, "top_p": 0.95, "top_k": 40, "penalty_repeat": 1, "presence": 0}
	if strings.HasPrefix(in.Arch, "qwen3") {
		v["temp"], v["top_k"] = 0.6, 20
		if strings.HasPrefix(in.Arch, "qwen35") {
			v["temp"], v["presence"] = 1, 1.5
		}
		if think == "off" {
			v["temp"], v["top_p"] = 0.7, 0.8
		}
	}
	for k, x := range in.sampling {
		v[k] = x
	}
	f := func(k string) *float64 { x := float64(int(v[k]*1000+0.5)) / 1000; return &x }
	c, k := autoContext(in, hw), int(v["top_k"])
	return Params{Context: &c, Temperature: f("temp"), TopP: f("top_p"), TopK: &k, RepeatPenalty: f("penalty_repeat"), PresencePenalty: f("presence")}
}

func (p Params) over(auto Params) Params {
	pick(&p.Context, auto.Context)
	pick(&p.TopK, auto.TopK)
	pick(&p.Temperature, auto.Temperature)
	pick(&p.TopP, auto.TopP)
	pick(&p.RepeatPenalty, auto.RepeatPenalty)
	pick(&p.PresencePenalty, auto.PresencePenalty)
	return p
}

func pick[T any](dst **T, v *T) {
	if *dst == nil {
		*dst = v
	}
}

func (a *App) info(ctx context.Context, id string) (ModelInfo, error) {
	if v, ok := a.infos.Load(id); ok {
		return v.(ModelInfo), nil
	}
	var in ModelInfo
	if p, ok := strings.CutPrefix(id, "file:"); ok {
		m, err := readGGUF(p)
		if err != nil {
			return in, err
		}
		in = modelInfo(m, fileSize(p))
	} else {
		res, err := a.call(ctx, "POST", "/api/show", map[string]string{"model": strings.TrimPrefix(id, "ollama:")})
		if err != nil {
			return in, err
		}
		defer res.Body.Close()
		var s struct {
			ModelInfo  map[string]any `json:"model_info"`
			Parameters string
		}
		if err := json.NewDecoder(res.Body).Decode(&s); err != nil {
			return in, err
		}
		in = modelInfo(s.ModelInfo, 0)
		if p, _ := s.ModelInfo["general.parameter_count"].(float64); p > 0 {
			in.Size = int64(p * 0.65)
		}
		names := map[string]string{"temperature": "temp", "top_p": "top_p", "top_k": "top_k", "repeat_penalty": "penalty_repeat"}
		for _, l := range strings.Split(s.Parameters, "\n") {
			if w := strings.Fields(l); len(w) == 2 && names[w[0]] != "" {
				if x, err := strconv.ParseFloat(w[1], 64); err == nil {
					in.sampling[names[w[0]]] = x
				}
			}
		}
	}
	a.infos.Store(id, in)
	return in, nil
}

func fileSize(p string) (n int64) {
	files := []string{p}
	if i := partRE.FindStringIndex(strings.ToLower(p)); i != nil {
		if l, _ := filepath.Glob(p[:i[0]] + "-*-of-*.gguf"); l != nil {
			files = l
		}
	}
	for _, f := range files {
		if i, err := os.Stat(f); err == nil {
			n += i.Size()
		}
	}
	return n
}

func (a *App) effective(ctx context.Context, s Settings) Settings {
	in, _ := a.info(ctx, s.Model)
	s.Params = s.PerModel[s.Model].over(autoParams(in, a.engine.hardware(), s.Think))
	return s
}
