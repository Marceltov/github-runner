package system

import (
	"context"
	"errors"
	"testing"
)

func TestRecorderMatchesLongestPrefix(t *testing.T) {
	r := &Recorder{Responses: map[string]Response{
		"docker compose":    {Out: []byte("short")},
		"docker compose up": {Out: []byte("long")},
	}}
	out, err := r.Output(context.Background(), Cmd{Name: "docker", Args: []string{"compose", "up", "-d"}})
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "long" {
		t.Fatalf("got %q, want the longest matching prefix's response", out)
	}
	if len(r.Calls) != 1 || r.Calls[0].Args[2] != "-d" {
		t.Fatalf("calls not recorded: %+v", r.Calls)
	}
}

func TestRecorderUnmatchedIsEmptySuccess(t *testing.T) {
	r := &Recorder{}
	if err := r.Run(context.Background(), Cmd{Name: "launchctl"}); err != nil {
		t.Fatal(err)
	}
}

func TestRecorderStartWaitReturnsErr(t *testing.T) {
	boom := errors.New("boom")
	r := &Recorder{Responses: map[string]Response{"run.sh": {Err: boom}}}
	p, err := r.Start(context.Background(), Cmd{Name: "run.sh"})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(p.Wait(), boom) {
		t.Fatal("Wait should return the response's error")
	}
}
