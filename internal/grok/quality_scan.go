package grok

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

const qualityLimit = 4 << 20

type qualityPart struct{ Text, Refusal string }
type qualityItem struct {
	Type, ID string
	Cipher   string `json:"encrypted_content"`
	Content  []qualityPart
}
type qualityResponse struct {
	Status string
	Output []qualityItem
	Usage  struct {
		Output  int `json:"output_tokens"`
		Details struct {
			Reasoning int `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
	}
}
type qualityScan struct {
	first                      time.Time
	plain, tool, done, skip    bool
	stub, recorded, failed     bool
	reasoning, output          int
	visible, aggregate, cipher int
	verdict                    string
	report                     func(string)
}

func (s *qualityScan) item(item qualityItem, final bool) {
	switch item.Type {
	case "reasoning":
		s.stub = s.stub || strings.TrimSpace(item.ID) != ""
		s.cipher = max(s.cipher, len(strings.TrimSpace(item.Cipher)))
		// Metadata and summaries are not streamed reasoning deltas.
	case "message":
		if !final {
			n := 0
			for _, p := range item.Content {
				if p.Text != "" {
					n += utf8.RuneCountInString(p.Text)
				} else {
					n += utf8.RuneCountInString(p.Refusal)
				}
			}
			s.aggregate = max(s.aggregate, n)
		}
	case "":
	default:
		s.tool = true
	}
}

func (s *qualityScan) record(reason string) {
	if s.recorded || s.skip {
		return
	}
	s.recorded = true
	s.verdict = reason
	s.report(reason)
}

// Classify the whole read before releasing its bytes: usage and ciphertext
// can arrive in the same chunk as the first visible delta.
func (s *qualityScan) decide(now time.Time, expired bool) (release bool, reason string) {
	visible := (max(s.visible, s.aggregate) + 3) / 4
	if s.skip {
		return true, ""
	}
	if s.tool && visible == 0 && s.output == 0 {
		return s.done, ""
	}
	billed := s.reasoning >= 80
	encrypted := s.cipher >= 256 && s.reasoning <= s.cipher/4
	fast := !s.first.IsZero() && now.Sub(s.first) < 2*time.Second
	if s.plain {
		total := s.output
		if total <= 0 {
			total = visible + s.reasoning
		}
		if fast && s.reasoning > 0 && float64(s.reasoning) >= 0.8*float64(total) {
			return true, "reasoning_burst"
		}
		return true, ""
	}
	if (fast && (billed || encrypted)) || (expired && visible > 0 && visible < 32 && billed) {
		return true, "reasoning_burst"
	}
	if s.cipher > 0 && s.reasoning == 0 && (visible >= 1024 || s.done && visible >= 8) {
		return true, "suspect_encrypted"
	}
	if encrypted {
		return s.done || visible >= 8 && !s.first.IsZero() && !fast, ""
	}
	if s.stub && !expired && !s.done {
		return false, ""
	}
	n := visible
	if n == 0 {
		n = s.output
	}
	if n >= 8 {
		if s.cipher > 0 {
			return true, "suspect_encrypted"
		}
		return true, "missing_reasoning"
	}
	if s.done && n == 0 && s.reasoning == 0 && !s.tool {
		return true, "empty_stream"
	}
	return s.done || expired && n > 0, ""
}

func (s *qualityScan) finish(r qualityResponse) {
	if s.done || s.skip {
		return
	}

	s.done = true
	total := 0
	for _, v := range r.Output {
		s.item(v, true)
		if v.Type == "message" {
			for _, p := range v.Content {
				if p.Text != "" {
					total += utf8.RuneCountInString(p.Text)
				} else {
					total += utf8.RuneCountInString(p.Refusal)
				}
			}
		}
	}
	s.aggregate = max(s.aggregate, total)
	s.reasoning = max(0, r.Usage.Details.Reasoning)
	s.output = max(0, r.Usage.Output)
	_, reason := s.decide(time.Now(), false)
	if reason == "" && s.tool && s.visible == 0 && s.aggregate == 0 {
		return
	}
	s.record(reason)
}

func (s *qualityScan) event(line []byte) {
	if s.skip || s.done {
		return
	}
	line = bytes.TrimSpace(line)
	if !bytes.HasPrefix(line, []byte("data:")) {
		return
	}
	data := bytes.TrimSpace(line[5:])
	if bytes.Equal(data, []byte("[DONE]")) {
		s.finish(qualityResponse{})
		return
	}
	var e struct {
		Type, Delta string
		Item        qualityItem
		Response    *qualityResponse
	}
	if json.Unmarshal(data, &e) != nil {
		return
	}
	switch e.Type {
	case "response.output_text.delta":
		if e.Delta != "" {

			if s.first.IsZero() {
				s.first = time.Now()
			}
			s.visible += utf8.RuneCountInString(e.Delta)
		}
	case "response.reasoning_text.delta", "response.reasoning_summary_text.delta":
		s.plain = s.plain || strings.TrimSpace(e.Delta) != ""
	case "response.output_item.added", "response.output_item.done":
		s.item(e.Item, false)
	case "response.completed", "response.failed", "response.incomplete":
		s.failed = e.Type != "response.completed"
		if e.Response != nil {
			s.finish(*e.Response)
		} else {
			s.finish(qualityResponse{})
		}
	case "error":
		s.failed = true
	default:
		if strings.Contains(e.Type, "_call.") || strings.Contains(e.Type, "_call_") {
			s.tool = true
		}
	}
}

// Only a clean EOF completes a pending scan. Prefix replay must not score bytes twice.
type qualityBody struct {
	ctx context.Context
	io.ReadCloser
	scan    *qualityScan
	pending []byte
	stream  bool
}

func (b *qualityBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.observe(p[:n], err)
	return n, err
}

func (b *qualityBody) observe(p []byte, err error) {
	n := len(p)
	s := b.scan
	if s.done || s.skip {
		return
	}
	if len(b.pending)+n > qualityLimit {
		s.skip = true
		b.pending = nil
		return
	}
	b.pending = append(b.pending, p[:n]...)
	if b.stream {
		for {
			i := bytes.IndexByte(b.pending, '\n')
			if i < 0 {
				break
			}
			s.event(b.pending[:i])
			b.pending = b.pending[i+1:]
		}
		if err == io.EOF {
			if len(b.pending) > 0 {
				s.event(b.pending)
			}
			if !s.done && !s.skip {
				s.finish(qualityResponse{})
			}
		}
	} else if err == io.EOF {
		var r qualityResponse
		if json.Unmarshal(b.pending, &r) == nil && r.Status == "completed" {
			s.finish(r)
		}
	}
}

type qualityReplay struct {
	io.Reader
	io.Closer
}
type qualityReadError struct{ err error }

func (e qualityReadError) Read([]byte) (int, error) { return 0, e.err }

// A pending read may outlive the hold deadline. Hand it to the consumer
// instead of waiting for a heartbeat or issuing a concurrent upstream read.
type qualityChunk struct {
	data []byte
	err  error
}
type pendingQualityRead struct {
	result <-chan qualityChunk
	body   *qualityBody
	reader io.Reader
}

func (p *pendingQualityRead) Read(dst []byte) (int, error) {
	if p.reader == nil {
		chunk := <-p.result
		p.body.observe(chunk.data, chunk.err)
		p.reader = io.MultiReader(bytes.NewReader(chunk.data), p.body.tail(chunk.err))
	}
	return p.reader.Read(dst)
}

func (b *qualityBody) tail(err error) io.Reader {
	if err != nil {
		return qualityReadError{err}
	}
	return b
}

func holdQuality(b *qualityBody, window time.Duration) (io.ReadCloser, bool) {
	var prefix bytes.Buffer
	s := b.scan
	ctx := b.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	timer := time.NewTimer(window)
	defer timer.Stop()
	var tail io.Reader = b
	buf := make([]byte, 32<<10)
	result := make(chan qualityChunk, 1)
	expired := false
	for prefix.Len() < qualityLimit {
		size := min(len(buf), qualityLimit-prefix.Len())
		go func() {
			n, err := b.ReadCloser.Read(buf[:size])
			result <- qualityChunk{buf[:n], err}
		}()
		var chunk qualityChunk
		// One outstanding read. A deadline without evidence must not start
		// another read or commit a heartbeat as a successful answer.
	wait:
		for {
			select {
			case <-ctx.Done():
				return qualityReplay{qualityReadError{context.Cause(ctx)}, b}, false
			case <-timer.C:
				expired = true
				if release, reason := s.decide(time.Now(), true); release {
					if reason != "" {
						s.record(reason)
					}
					return qualityReplay{io.MultiReader(&prefix, &pendingQualityRead{result: result, body: b}), b}, reason != ""
				}
			case chunk = <-result:
				break wait
			}
		}
		prefix.Write(chunk.data)
		tail = b.tail(chunk.err)
		b.observe(chunk.data, chunk.err)
		if chunk.err != nil && chunk.err != io.EOF {
			if errors.Is(chunk.err, ErrGrokSemanticIdle) && ctx.Err() == nil {
				s.record("empty_stream")
			}
			break
		}
		release, reason := s.decide(time.Now(), expired)
		if reason != "" {
			s.record(reason)
		}
		if !release && chunk.err == nil {
			continue
		}
		break
	}
	return qualityReplay{io.MultiReader(&prefix, tail), b}, s.verdict != ""
}
