package run

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

var (
	readyTimeout = 30 * time.Second
	stopGrace    = 5 * time.Second
)

type service struct {
	name string
	cmd  *exec.Cmd
	log  *os.File
	done chan struct{} // closed once the process has exited
}

// startService runs s until stop and waits for its ready URL to answer.
func startService(ctx context.Context, s Service, dir, logDir string) (*service, error) {
	if answers(ctx, s.Ready) {
		return nil, fmt.Errorf("service %s: something already answers at its ready URL; stop it first", s.Name)
	}
	log, err := os.Create(filepath.Join(logDir, s.Name+".log"))
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(s.Run[0], s.Run[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, log, log
	ownGroup(cmd)
	if err := cmd.Start(); err != nil {
		_ = log.Close()
		return nil, fmt.Errorf("service %s: %w", s.Name, err)
	}
	svc := &service{name: s.Name, cmd: cmd, log: log, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait() // the exit itself is what matters; output is in the log
		close(svc.done)
	}()
	// Cancelling must reach the service at once: a hanging device command could hold up the normal stop.
	context.AfterFunc(ctx, func() {
		if svc.alive() == nil {
			signalGroup(cmd, false)
		}
	})
	deadline := time.Now().Add(readyTimeout)
	for !answers(ctx, s.Ready) {
		err := svc.alive()
		if err == nil && time.Now().After(deadline) {
			err = fmt.Errorf("service %s: not ready after %s, see logs/%s.log", s.Name, readyTimeout, s.Name)
		}
		if err = errors.Join(err, pause(ctx, 200*time.Millisecond)); err != nil {
			svc.stop()
			return nil, err
		}
	}
	return svc, nil
}

func (s *service) alive() error {
	select {
	case <-s.done:
		return fmt.Errorf("service %s stopped, see logs/%s.log", s.name, s.name)
	default:
		return nil
	}
}

// stop ends the process and its children, by force after stopGrace.
func (s *service) stop() {
	signalGroup(s.cmd, false)
	select {
	case <-s.done:
	case <-time.After(stopGrace):
	}
	signalGroup(s.cmd, true) // also catches children that outlived their parent
	<-s.done
	_ = s.log.Close()
}

// answers reports whether url gives any HTTP response.
func answers(ctx context.Context, url string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return true
}

func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
