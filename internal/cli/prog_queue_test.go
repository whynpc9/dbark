package cli

import (
	"os/exec"
	"testing"
)

func TestSuggestedCommandsQuoteTheDirectory(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell")
	}
	for _, dir := range []string{"runs/prog-1", "a b", "$(echo x)", "`echo x`", "it's", `back\slash`, "a;b|c>d&e", "~", "*", "$HOME", "#x", "!x", "a\nb", "\"", "迁移"} {
		out, err := exec.Command(sh, "-c", "printf %s "+shellWord(dir, '/')).Output()
		if err != nil || string(out) != dir {
			t.Errorf("%q became %q: %v", dir, out, err)
		}
	}
	if got := shellWord(`C:\runs\prog`, '\\'); got != `C:\runs\prog` {
		t.Error(got)
	}
	if got := shellWord("runs/prog", '/'); got != "runs/prog" {
		t.Error(got)
	}
}
