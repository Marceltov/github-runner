package macos

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/system"
)

func listFixture(t *testing.T) []byte {
	b, err := os.ReadFile("testdata/simctl-list.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPickNewest(t *testing.T) {
	dt, rt, err := pickSimulator(listFixture(t), "")
	if err != nil {
		t.Fatal(err)
	}
	if dt != "com.apple.CoreSimulator.SimDeviceType.iPhone-18-Pro" || rt != "com.apple.CoreSimulator.SimRuntime.iOS-27-2" {
		t.Fatalf("got %s %s", dt, rt)
	}
}

func TestPickNamed(t *testing.T) {
	dt, rt, err := pickSimulator(listFixture(t), "iPhone 17, iOS 26.1")
	if err != nil {
		t.Fatal(err)
	}
	if dt != "com.apple.CoreSimulator.SimDeviceType.iPhone-17" || rt != "com.apple.CoreSimulator.SimRuntime.iOS-26-1" {
		t.Fatalf("got %s %s", dt, rt)
	}
	// Two runtimes are named iOS 27.2: the one supporting the device wins.
	dt, rt, _ = pickSimulator(listFixture(t), "iPhone Duo,iOS 27.2")
	if rt != "com.apple.CoreSimulator.SimRuntime.iOS-27-2-iPhone19-4" || dt != "com.apple.CoreSimulator.SimDeviceType.iPhone-Duo" {
		t.Fatalf("got %s %s", dt, rt)
	}
}

func TestPickUnknownErrors(t *testing.T) {
	for _, want := range []string{"iPhone 99,iOS 27.2", "iPhone 17,iOS 1.0", "no comma", "iPhone 19,iOS 28.0"} {
		if _, _, err := pickSimulator(listFixture(t), want); err == nil {
			t.Errorf("%q accepted", want)
		}
	}
}

func hookEnv(t *testing.T, rec *system.Recorder) runner.Env {
	e := runner.Env{State: t.TempDir(), Exec: rec, Out: io.Discard}
	os.MkdirAll(e.Dir("h-xcode-01"), 0o755)
	os.WriteFile(filepath.Join(e.Dir("h-xcode-01"), ".env"), []byte("RUNNER_KIND=macos\nSIMULATOR=\n"), 0o600)
	return e
}

func TestJobStartedRecreates(t *testing.T) {
	rec := &system.Recorder{Responses: map[string]system.Response{"xcrun simctl list -j": {Out: listFixture(t)}}}
	if err := JobStarted(context.Background(), hookEnv(t, rec), "h-xcode-01"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"xcrun simctl list -j",
		"xcrun simctl shutdown AAAA", "xcrun simctl delete AAAA",
		"xcrun simctl shutdown CCCC", "xcrun simctl delete CCCC",
		"xcrun simctl create h-xcode-01 com.apple.CoreSimulator.SimDeviceType.iPhone-18-Pro com.apple.CoreSimulator.SimRuntime.iOS-27-2",
	}
	if got := rec.Commands(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestJobCompletedDeletes(t *testing.T) {
	rec := &system.Recorder{Responses: map[string]system.Response{"xcrun simctl list -j": {Out: listFixture(t)}}}
	if err := JobCompleted(context.Background(), hookEnv(t, rec), "h-xcode-01"); err != nil {
		t.Fatal(err)
	}
	want := []string{"xcrun simctl list -j", "xcrun simctl shutdown AAAA", "xcrun simctl delete AAAA", "xcrun simctl shutdown CCCC", "xcrun simctl delete CCCC"}
	if got := rec.Commands(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}
