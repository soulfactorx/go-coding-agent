package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// post sends body as JSON and returns the streaming response, or an *APIError.
func post(ctx context.Context, client *http.Client, url string, header http.Header, body any) (*http.Response, error) {
	buf, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return nil, err
	}
	req.Header = header
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("User-Agent", "gca")
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &APIError{Message: err.Error(), Retryable: true}
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	e := &APIError{Status: resp.StatusCode, Message: strings.TrimSpace(string(raw))}
	var wire struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &wire) == nil && wire.Error.Message != "" {
		e.Type, e.Message = wire.Error.Type, wire.Error.Message
	}
	if e.Message == "" {
		e.Message = resp.Status
	}
	e.RetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"))
	switch {
	case resp.StatusCode == 408, resp.StatusCode == 429, resp.StatusCode >= 500:
		e.Retryable = true
	}
	return nil, e
}

func parseRetryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	if s, err := strconv.ParseFloat(v, 64); err == nil && s >= 0 {
		return time.Duration(s * float64(time.Second))
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// readSSE calls fn with the data of every server-sent event until EOF, or
// until fn returns done or an error.
func readSSE(r io.Reader, fn func(data []byte) (done bool, err error)) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var data []byte
	flush := func() (bool, error) {
		if len(data) == 0 {
			return false, nil
		}
		d := data
		data = nil
		return fn(d)
	}
	for {
		line, err := br.ReadBytes('\n') // no line-length limit, unlike bufio.Scanner
		trimmed := bytes.TrimRight(line, "\r\n")
		switch {
		case len(trimmed) == 0 && len(line) > 0:
			if done, ferr := flush(); done || ferr != nil {
				return ferr
			}
		case bytes.HasPrefix(trimmed, []byte("data:")):
			if data != nil {
				data = append(data, '\n')
			}
			data = append(data, bytes.TrimPrefix(trimmed[5:], []byte(" "))...)
		}
		if err != nil {
			if _, ferr := flush(); ferr != nil {
				return ferr
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// streamErr turns a mid-stream failure into the error callers expect.
func streamErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var api *APIError
	if errors.As(err, &api) {
		return api
	}
	return &APIError{Message: "stream interrupted: " + err.Error(), Retryable: true}
}

// setInput stores accumulated tool arguments on b, keeping malformed input
// separate so that it is reported to the model and never executed.
func setInput(b *Block, raw string) {
	if strings.TrimSpace(raw) == "" {
		raw = "{}"
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &obj); err != nil || obj == nil {
		b.Input = json.RawMessage("{}")
		b.InvalidInput = raw
		return
	}
	b.Input = json.RawMessage(raw)
}

// finishPartial reduces an interrupted response to the parts that are safe to
// keep in history: nothing unsigned, and no tool call that will never run.
func finishPartial(m *Message) {
	kept := m.Content[:0]
	for _, b := range m.Content {
		if b.Type == BlockText && strings.TrimSpace(b.Text) != "" {
			kept = append(kept, b)
		}
	}
	m.Content = kept
	m.StopReason = StopAborted
}
