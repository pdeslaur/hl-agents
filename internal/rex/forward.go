package rex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const (
	forwardTimeout = 15 * time.Second
	// stopTimeout is how long rex gets to remove a forward before it's killed.
	stopTimeout = 5 * time.Second
)

// Forward makes the server's Unix socket remote available at local, in a block of the session, until stop is
// called or ctx is done. It returns once local exists. The caller must call stop.
func (c Client) Forward(ctx context.Context, sessionID, local, remote string) (stop func(), _ error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, c.bin(), c.args("forward", "new", "-s", sessionID, "-L", local+":"+remote)...)
	cmd.Stderr = &stderr
	// Interrupted, rex removes the forward's block and socket.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGINT) }
	cmd.WaitDelay = stopTimeout
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	stop = func() {
		_ = cmd.Process.Signal(syscall.SIGINT) // may have exited
		select {
		case <-exited:
		case <-time.After(stopTimeout):
			_ = cmd.Process.Kill()
			<-exited
		}
	}

	deadline := time.After(forwardTimeout)
	for {
		if _, err := os.Stat(local); err == nil {
			return stop, nil
		}
		var err error
		select {
		case <-exited:
			err = fmt.Errorf("rex forward failed: %s", strings.TrimSpace(stderr.String()))
		case <-deadline:
			err = errors.New("rex forward didn't start in time")
		case <-ctx.Done():
			err = ctx.Err()
		case <-time.After(50 * time.Millisecond):
			continue
		}
		stop()
		return nil, err
	}
}
