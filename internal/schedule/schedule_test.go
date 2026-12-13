package schedule

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/system"
)

const line = "0 * * * * '/usr/bin/github-runner' prune >> /var/log/prune-github-runner.log 2>&1"

// cron is a fake crontab: `crontab -l` prints it, `crontab <file>` replaces it.
type cron struct {
	*system.Recorder
	table string
}

func (c *cron) Output(ctx context.Context, cmd system.Cmd) ([]byte, error) {
	c.Recorder.Output(ctx, cmd)
	return []byte(c.table), nil
}

func (c *cron) Run(ctx context.Context, cmd system.Cmd) error {
	c.Recorder.Run(ctx, cmd)
	if cmd.Name == "crontab" && len(cmd.Args) == 1 {
		b, err := os.ReadFile(cmd.Args[0])
		c.table = string(b)
		return err
	}
	return nil
}

func env(t *testing.T, x system.Exec) runner.Env {
	return runner.Env{State: t.TempDir(), Exec: x, Out: io.Discard, Home: t.TempDir(), UID: 501, Executable: "/usr/bin/github-runner"}
}

func TestCronIdempotent(t *testing.T) {
	c := &cron{Recorder: &system.Recorder{}, table: "5 4 * * * other\n"}
	e := env(t, c)
	for range 2 {
		if err := Install(context.Background(), e, "linux", false); err != nil {
			t.Fatal(err)
		}
	}
	if c.table != "5 4 * * * other\n"+line+"\n" {
		t.Fatalf("table:\n%s", c.table)
	}
}

func TestCronRemove(t *testing.T) {
	c := &cron{Recorder: &system.Recorder{}, table: "5 4 * * * other\n" + line + "\n"}
	if err := Install(context.Background(), env(t, c), "linux", true); err != nil {
		t.Fatal(err)
	}
	if c.table != "5 4 * * * other\n" {
		t.Fatalf("table:\n%s", c.table)
	}
}

func TestLaunchdPruneKeepsLabel(t *testing.T) {
	rec := &system.Recorder{}
	e := env(t, rec)
	if err := Install(context.Background(), e, "darwin", false); err != nil {
		t.Fatal(err)
	}
	plist := filepath.Join(e.Home, "Library", "LaunchAgents", "com.github-runner.prune-dind.plist")
	b, err := os.ReadFile(plist)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"<string>com.github-runner.prune-dind</string>", "<string>/usr/bin/github-runner</string>\n        <string>prune</string>\n        <string>--dind-only</string>", "<key>Minute</key>\n        <integer>0</integer>"} {
		if !strings.Contains(string(b), s) {
			t.Fatalf("plist lacks %q:\n%s", s, b)
		}
	}
	if got := rec.Commands(); len(got) != 2 || got[1] != "launchctl bootstrap gui/501 "+plist {
		t.Fatalf("%q", got)
	}
	if err := Install(context.Background(), e, "darwin", true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(plist); !os.IsNotExist(err) {
		t.Fatal("plist not removed")
	}
}
