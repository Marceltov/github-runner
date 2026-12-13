package system

import (
	"context"
	"os"
	"strings"
	"sync"
)

// Response is what a Recorder answers for a matching command.
type Response struct {
	Out []byte
	Err error
	// BlockUntilSignal makes a started process's Wait block until it gets a
	// signal, like a runner waiting for jobs.
	BlockUntilSignal bool
}

// Recorder is an Exec for tests: it records every command and answers from
// Responses, keyed by "name arg1 arg2 …"; the longest key that is a prefix of
// the command wins. Unmatched commands succeed with no output.
type Recorder struct {
	mu        sync.Mutex
	Calls     []Cmd
	Responses map[string]Response
	Signals   []os.Signal
}

func key(c Cmd) string { return strings.TrimSpace(c.Name + " " + strings.Join(c.Args, " ")) }

func (r *Recorder) answer(c Cmd) Response {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Calls = append(r.Calls, c)
	k := key(c)
	best, found := "", false
	for prefix := range r.Responses {
		if (k == prefix || strings.HasPrefix(k, prefix+" ")) && len(prefix) >= len(best) {
			best, found = prefix, true
		}
	}
	if !found {
		return Response{}
	}
	return r.Responses[best]
}

// Commands returns the recorded commands as "name arg1 arg2 …" strings.
func (r *Recorder) Commands() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.Calls))
	for i, c := range r.Calls {
		out[i] = key(c)
	}
	return out
}

func (r *Recorder) Output(_ context.Context, c Cmd) ([]byte, error) {
	resp := r.answer(c)
	return resp.Out, resp.Err
}

func (r *Recorder) Run(_ context.Context, c Cmd) error { return r.answer(c).Err }

func (r *Recorder) Start(_ context.Context, c Cmd) (Process, error) {
	resp := r.answer(c)
	p := &recordedProcess{r: r, resp: resp, signalled: make(chan struct{})}
	return p, nil
}

type recordedProcess struct {
	r         *Recorder
	resp      Response
	once      sync.Once
	signalled chan struct{}
}

func (p *recordedProcess) Wait() error {
	if p.resp.BlockUntilSignal {
		<-p.signalled
		return nil
	}
	return p.resp.Err
}

func (p *recordedProcess) Signal(s os.Signal) error {
	p.r.mu.Lock()
	p.r.Signals = append(p.r.Signals, s)
	p.r.mu.Unlock()
	p.once.Do(func() { close(p.signalled) })
	return nil
}
