package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxWait  = 45 * time.Second // below the 60s limit many clients put on one call
	stopWait = 15 * time.Second
)

type replay struct {
	id, out string
	cancel  context.CancelFunc
	done    chan struct{} // closed once the replay has ended and its services are stopped

	mu       sync.Mutex
	progress []string
	result   any // result and err are set before done is closed
	err      error
}

type startIn struct {
	Recipe string `json:"recipe" jsonschema:"path of the recipe file"`
	Out    string `json:"out" jsonschema:"new or empty folder for the images and result.json"`
	Only   string `json:"only,omitempty" jsonschema:"save only this step's image, then stop; earlier steps still run"`
}

type statusIn struct {
	ID          string   `json:"id" jsonschema:"run id from run_start"`
	WaitSeconds int      `json:"wait_seconds,omitempty" jsonschema:"wait up to this long for the replay to end, at most 45"`
	Images      []string `json:"images,omitempty" jsonschema:"step ids whose annotated images to return; 'failure' is the screen where a step failed"`
}

type stopIn struct {
	ID string `json:"id" jsonschema:"run id from run_start"`
}

func (s *server) runStart(_ context.Context, _ *sdk.CallToolRequest, in startIn) (*sdk.CallToolResult, any, error) {
	if in.Out == "" {
		return nil, nil, errors.New("out is empty")
	}
	out, err := filepath.Abs(in.Out)
	if err != nil {
		return nil, nil, err
	}
	play, err := s.cfg.LoadRecipe(in.Recipe)
	if err != nil {
		return nil, nil, err
	}
	select {
	case s.device <- struct{}{}:
	default:
		return nil, nil, errors.New("the device is in use by another replay or sim command; try again when it has ended")
	}
	ctx, cancel := context.WithCancel(s.ctx)
	r := &replay{out: out, cancel: cancel, done: make(chan struct{})}
	s.mu.Lock()
	r.id = fmt.Sprintf("run-%d", len(s.runs)+1)
	s.runs = append(s.runs, r)
	s.mu.Unlock()
	go func() {
		defer cancel()
		r.result, r.err = play(ctx, out, in.Only, r.note)
		<-s.device
		close(r.done)
	}()
	return text(fmt.Sprintf("started %s, output folder %s\nfollow it with run_status", r.id, out)), nil, nil
}

func (s *server) runStatus(ctx context.Context, _ *sdk.CallToolRequest, in statusIn) (*sdk.CallToolResult, any, error) {
	r, err := s.find(in.ID)
	if err != nil {
		return nil, nil, err
	}
	r.wait(ctx, min(time.Duration(in.WaitSeconds)*time.Second, maxWait))
	res := r.status()
	for _, id := range in.Images {
		res.Content = append(res.Content, imageContent(filepath.Join(r.out, filepath.Base(id)+".png"))...)
	}
	return res, nil, nil
}

func (s *server) runStop(ctx context.Context, _ *sdk.CallToolRequest, in stopIn) (*sdk.CallToolResult, any, error) {
	r, err := s.find(in.ID)
	if err != nil {
		return nil, nil, err
	}
	r.cancel()
	r.wait(ctx, stopWait)
	res := r.status()
	res.IsError = false // ending early is what was asked for
	return res, nil, nil
}

func (s *server) find(id string) (*replay, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.runs {
		if r.id == id {
			return r, nil
		}
	}
	return nil, fmt.Errorf("unknown run %q; ids end with the server, but result.json stays in the output folder", id)
}

// active returns the id of the replay that is running, if any.
func (s *server) active() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.runs {
		if !r.ended() {
			return r.id
		}
	}
	return ""
}

// wait blocks until every replay has ended.
func (s *server) wait() {
	s.mu.Lock()
	runs := s.runs
	s.mu.Unlock()
	for _, r := range runs {
		<-r.done
	}
}

func (r *replay) note(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.progress = append(r.progress, line)
}

func (r *replay) ended() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

func (r *replay) wait(ctx context.Context, d time.Duration) {
	select {
	case <-r.done:
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (r *replay) status() *sdk.CallToolResult {
	ended := r.ended() // before reading progress, so an ended replay shows all of it
	r.mu.Lock()
	lines := strings.Join(r.progress, "\n")
	r.mu.Unlock()
	if !ended {
		return text(fmt.Sprintf("%s: running\n%s", r.id, lines))
	}
	state := "done, all steps ok"
	if r.err != nil {
		state = "failed: " + r.err.Error()
	}
	msg := fmt.Sprintf("%s: %s\noutput folder %s\n%s", r.id, state, r.out, lines)
	if b, err := json.MarshalIndent(r.result, "", "  "); err == nil && string(b) != "null" {
		msg += "\n" + string(b)
	}
	res := text(msg)
	res.IsError = r.err != nil
	return res
}
