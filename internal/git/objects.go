//go:build unix

package git

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ObjectSession manages one persistent git cat-file --batch (or --batch-check)
// subprocess, answering one object request at a time with per-request timeouts
// and bounded payload reads. Call Close when finished to reap the child process.
type ObjectSession struct {
	mu       sync.Mutex
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stdout   *bufio.Reader
	timeout  time.Duration
	contents bool
	broken   bool
	closed   bool
}

// StartObjectSession starts git cat-file --batch (when contents is true) or
// --batch-check (when contents is false) inside repo, bounding every Get call
// by timeout.
func StartObjectSession(repo *Repo, contents bool, timeout time.Duration) (*ObjectSession, error) {
	if repo == nil {
		return nil, &NotARepoError{Path: ""}
	}
	mode := "--batch-check"
	if contents {
		mode = "--batch"
	}
	cmd := repo.buildCommand(context.Background(), []string{"cat-file", mode}, true)
	cmd.Stderr = nil

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		closeIgnored(stdin)
		return nil, err
	}
	if startErr := cmd.Start(); startErr != nil {
		closeIgnored(stdin)
		closeIgnored(stdout)
		return nil, startErr
	}

	return &ObjectSession{
		cmd:      cmd,
		stdin:    stdin,
		stdout:   bufio.NewReader(stdout),
		timeout:  timeout,
		contents: contents,
	}, nil
}

// Get looks up name (an object ID, <commit>^{tree}, or <commit>:<path>).
// For a --batch session, objects of at most max bytes are returned with their
// bytes; larger objects are drained cleanly so the stream stays in step and
// ErrTooLarge is returned without breaking the session.
func (s *ObjectSession) Get(name string, max uint64) (Object, error) {
	if name == "" || strings.ContainsAny(name, "\n\r\x00") || strings.TrimSpace(name) != name {
		return nil, &InvalidPathError{Path: name}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.broken || s.closed {
		return nil, errors.New("git cat-file stopped earlier")
	}

	var timedOut atomic.Bool
	stopTimer := make(chan struct{})
	timerDone := make(chan struct{})
	go func() {
		defer close(timerDone)
		t := time.NewTimer(s.timeout)
		defer t.Stop()
		select {
		case <-stopTimer:
			return
		case <-t.C:
			timedOut.Store(true)
			if s.cmd.Process != nil {
				if killErr := s.cmd.Process.Kill(); killErr != nil {
					_ = killErr
				}
			}
		}
	}()

	ans, err := s.ask(name, max)
	close(stopTimer)
	<-timerDone

	if err != nil {
		if timedOut.Load() {
			s.broken = true
			return nil, &TimeoutError{Action: "cat-file " + name}
		}
		if errors.Is(err, ErrTooLarge) {
			return nil, err
		}
		s.broken = true
		return nil, err
	}
	return ans, nil
}

func (s *ObjectSession) ask(name string, max uint64) (Object, error) {
	if s.stdin == nil {
		return nil, errors.New("git cat-file has no input")
	}
	if _, err := io.WriteString(s.stdin, name+"\n"); err != nil {
		return nil, err
	}

	headerBytes, err := s.stdout.ReadBytes('\n')
	if err != nil && len(headerBytes) == 0 {
		return nil, errors.New("git cat-file ended mid-answer")
	}
	if len(headerBytes) == 0 || headerBytes[len(headerBytes)-1] != '\n' {
		return nil, errors.New("git cat-file ended mid-answer")
	}
	header := string(headerBytes[:len(headerBytes)-1])
	if rest, ok := strings.CutPrefix(header, name); ok && (rest == " missing" || rest == " ambiguous") {
		return MissingObject{}, nil
	}

	parts := strings.Split(header, " ")
	if len(parts) != 3 {
		return nil, fmt.Errorf("unexpected cat-file answer %q", header)
	}
	oid, kind, sizeStr := parts[0], parts[1], parts[2]
	if oidErr := CheckOID(oid); oidErr != nil {
		return nil, oidErr
	}
	size, parseErr := strconv.ParseUint(sizeStr, 10, 64)
	if parseErr != nil {
		return nil, errors.New("unreadable object size")
	}

	if !s.contents {
		return FoundObject{
			OID:     oid,
			Kind:    kind,
			Size:    size,
			HasData: false,
		}, nil
	}

	if max > uint64(math.MaxInt-1) {
		max = uint64(math.MaxInt - 1)
	}
	if size > max {
		// Drain the object payload plus its trailing newline so subsequent answers remain aligned.
		if skipErr := skipBytes(s.stdout, size); skipErr != nil {
			return nil, errors.New("git cat-file ended mid-object")
		}
		if skipErr := skipBytes(s.stdout, 1); skipErr != nil {
			return nil, errors.New("git cat-file ended mid-object")
		}
		return nil, &TooLargeError{Path: name, Size: size}
	}

	if size > uint64(math.MaxInt-1) {
		return nil, &TooLargeError{Path: name, Size: size}
	}
	length := int(size)
	buf := make([]byte, length+1)
	if _, readErr := io.ReadFull(s.stdout, buf); readErr != nil {
		return nil, readErr
	}
	if buf[length] != '\n' {
		return nil, errors.New("git cat-file answer out of step")
	}
	return FoundObject{
		OID:     oid,
		Kind:    kind,
		Size:    size,
		Data:    buf[:length],
		HasData: true,
	}, nil
}

func skipBytes(r io.Reader, n uint64) error {
	remaining := n
	for remaining > 0 {
		chunk := int64(math.MaxInt64)
		if remaining < uint64(math.MaxInt64) {
			chunk = int64(remaining)
		}
		copied, err := io.CopyN(io.Discard, r, chunk)
		if err != nil || copied != chunk || copied < 0 {
			if err != nil {
				return err
			}
			return io.ErrUnexpectedEOF
		}
		remaining -= uint64(copied)
	}
	return nil
}

// Close closes the session's stdin pipe so git exits cleanly, waiting up to two
// seconds before killing and reaping the child process. Safe to call repeatedly.
func (s *ObjectSession) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return nil
	}
	s.closed = true

	if s.stdin != nil {
		closeIgnored(s.stdin)
		s.stdin = nil
	}

	waitCh := make(chan struct{}, 1)
	go func() {
		if waitErr := s.cmd.Wait(); waitErr != nil {
			_ = waitErr
		}
		close(waitCh)
	}()

	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()

	select {
	case <-waitCh:
	case <-timer.C:
		if s.cmd.Process != nil {
			if killErr := s.cmd.Process.Kill(); killErr != nil {
				_ = killErr
			}
		}
		<-waitCh
	}
	return nil
}

type logKey struct {
	base string
	head string
}

type rangeCommit struct {
	id       string
	trailers []string
	subject  string
}

type rangeLog struct {
	commits []rangeCommit
}

type objectCache struct {
	sessionMu sync.Mutex
	contents  *ObjectSession

	treesMu sync.Mutex
	trees   map[string][]TreeEntry

	logsMu sync.Mutex
	logs   map[logKey]*rangeLog
}

func newObjectCache() *objectCache {
	return &objectCache{
		trees: make(map[string][]TreeEntry),
		logs:  make(map[logKey]*rangeLog),
	}
}

func (c *objectCache) get(repo *Repo, name string, max uint64) (Object, error) {
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()

	if c.contents == nil || c.contents.isBrokenOrClosed() {
		if c.contents != nil {
			closeIgnored(c.contents)
			c.contents = nil
		}
		sess, err := StartObjectSession(repo, true, localTimeout)
		if err != nil {
			return nil, err
		}
		c.contents = sess
	}
	return c.contents.Get(name, max)
}

func (s *ObjectSession) isBrokenOrClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.broken || s.closed
}

func (c *objectCache) close() error {
	c.sessionMu.Lock()
	sess := c.contents
	c.contents = nil
	c.sessionMu.Unlock()

	if sess != nil {
		return sess.Close()
	}
	return nil
}
