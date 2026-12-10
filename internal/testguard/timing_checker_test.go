package testguard_test

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckTiming(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, source, problem string
		want                  int
	}{
		{"literal", "time.Sleep(5)", unmarkedProblem, 1},
		{"named", "time.Sleep(short)", unmarkedProblem, 1},
		{"expression", "time.Sleep(time.Second / 10)", unmarkedProblem, 1},
		{"long", "time.Sleep(time.Second)", "", 0},
		{"unknown", "time.Sleep(variable)", "", 0},
		{"valid marker", "time.Sleep(5) //timing:ok expected timeout", "", 1},
		{"empty marker", "time.Sleep(5) //timing:ok", "empty marker reason", 1},
		{"stale marker", "time.Sleep(time.Second) //timing:ok old", "stale marker", 1},
		{"deadline", "context.WithDeadline(context.Background(), time.Now().Add(short))", unmarkedProblem, 1},
		{"after", "time.After(short)", unmarkedProblem, 1},
		{"timer", "time.NewTimer(short)", unmarkedProblem, 1},
		{"tick", "time.Tick(short)", unmarkedProblem, 1},
		{"ticker", "time.NewTicker(short)", unmarkedProblem, 1},
		{"after func", "time.AfterFunc(short, func(){})", unmarkedProblem, 1},
		{"timeout", "context.WithTimeout(context.Background(), short)", unmarkedProblem, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFixture(t, root, "constants.go", "package fixture\nimport \"time\"\nconst short = 50*time.Millisecond\n")
			writeFixture(t, root, "example_test.go", "package fixture\nimport (\"time\"; \"context\")\nfunc f() { "+tc.source+"\n}\n")
			got, err := checkTiming(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != tc.want {
				t.Fatalf("got %d findings, want %d: %+v", len(got), tc.want, got)
			}
			if tc.want > 0 && got[0].problem != tc.problem {
				t.Errorf("problem = %q, want %q", got[0].problem, tc.problem)
			}
		})
	}
}

func writeFixture(t *testing.T, root, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckTimingExternalPackageConstant(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFixture(t, root, "example_test.go", "package fixture_test\nimport \"time\"\nconst (short = time.Millisecond; inherited)\nfunc f() { time.Sleep(inherited) }\n")
	got, err := checkTiming(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].problem != unmarkedProblem {
		t.Fatalf("unexpected findings: %+v", got)
	}
}
