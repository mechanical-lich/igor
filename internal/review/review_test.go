package review

import (
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

func TestCompareGivesBothTexts(t *testing.T) {
	sides := func(diff []edit) (before, after []string) {
		for _, e := range diff {
			if e.op != '+' {
				before = append(before, e.text)
			}
			if e.op != '-' {
				after = append(after, e.text)
			}
		}
		return before, after
	}
	check := func(a, b string) []edit {
		t.Helper()
		diff := compare(a, b)
		before, after := sides(diff)
		if fmt.Sprintf("%q", before) != fmt.Sprintf("%q", splitLines(a)) || fmt.Sprintf("%q", after) != fmt.Sprintf("%q", splitLines(b)) {
			t.Fatalf("comparing %q with %q gave %v", a, b, diff)
		}
		return diff
	}
	rng := rand.New(rand.NewPCG(1, 2))
	text := func(n int) string {
		var b strings.Builder
		for range rng.IntN(n) {
			b.WriteString(string(rune('a'+rng.IntN(4))) + "\n")
		}
		return b.String()
	}
	for range 3000 {
		check(text(12), text(12))
	}
	for _, c := range []struct {
		a, b           string
		added, removed int
	}{
		{"", "", 0, 0}, {"", "x\n", 1, 0}, {"x\n", "", 0, 1}, {"x\n", "x", 1, 1},
		{"a\nb\nc\nd\ne\n", "a\nc\nX\nd\ne\nf\n", 2, 1},
		{strings.Repeat("old\n", 3000), strings.Repeat("new\n", 3000), 3000, 3000}, // too different to match up
	} {
		if added, removed := count(check(c.a, c.b)); added != c.added || removed != c.removed {
			t.Errorf("%.20q to %.20q: %d added, %d removed", c.a, c.b, added, removed)
		}
	}
}

// rig is a workspace and a store with one schedule approved in it.
type rig struct {
	t     *testing.T
	sb    *sandbox.Sandbox
	store *tasks.Store
	id    string
	fp    string
}

func approved(t *testing.T, files map[string]string) *rig {
	t.Helper()
	cfg := config.Default()
	cfg.Home = t.TempDir()
	cfg.Workspace = filepath.Join(cfg.Home, "workspace")
	sb, err := sandbox.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	r := &rig{t: t, sb: sb, store: tasks.Open(cfg.TaskDir())}
	for path, text := range files {
		r.write(path, text)
	}
	v, ok := plugin.Read(sb, "p", "")
	if !ok {
		t.Fatal("no plugin")
	}
	sch, err := r.store.AddSchedule(tasks.Work{Kind: tasks.KindPlugin, Plugin: "p"}, tasks.Timing{Every: "1h"}, v, 5)
	if err != nil {
		t.Fatal(err)
	}
	r.id, r.fp = sch.ID, v.Fingerprint
	return r
}

func (r *rig) write(path, text string) {
	r.t.Helper()
	if err := r.sb.WriteFile(path, text); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) look() *Review { return Look(r.store, r.sb, r.id, "p", r.fp, nil) }

func (r *rig) hows() string {
	var hows []string
	for _, c := range r.look().Changes {
		hows = append(hows, c.Path+" "+string(c.How))
	}
	return strings.Join(hows, ", ")
}

func TestEveryKindOfChange(t *testing.T) {
	r := approved(t, map[string]string{
		"plugins/p.bas":     "import \"a\"\nimport \"b\"\nimport \"c\"\nrun\n",
		"plugins/lib/a.bas": "one\ntwo\n", "plugins/lib/b.bas": "bee\n", "plugins/lib/c.bas": "sea\n",
	})
	if !r.look().Same(r.fp) || r.hows() != "" {
		t.Fatalf("nothing changed, but: %s", r.hows())
	}
	r.write("plugins/lib/a.bas", "one\n2\n")
	if got := r.hows(); got != "plugins/lib/a.bas changed" {
		t.Errorf("an import changed: %s", got)
	}
	r.write("plugins/p.bas", "import \"a\"\nimport \"c\"\nimport \"d\"\nrun\n")
	r.write("plugins/lib/d.bas", "dee\n")
	want := "plugins/p.bas changed, plugins/lib/a.bas changed, plugins/lib/b.bas no longer imported, plugins/lib/d.bas newly imported"
	if got := r.hows(); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	text := r.look().Text(QuestionLines)
	for _, want := range []string{
		"  plugins/p.bas: changed, 1 line added and 1 removed\n    by a chat or by hand, as far as igor knows; the file was last changed on ",
		"  plugins/lib/b.bas: no longer imported\n", "  plugins/lib/d.bas: newly imported, 1 line added and 0 removed\n",
		"\nplugins/lib/a.bas\n  (line 1)\n    one\n  - two\n  + 2\n", "  + dee\n", "  + import \"d\"\n", "  - import \"b\"\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "bee") || strings.Contains(text, "sea") {
		t.Errorf("shows files that are not different:\n%s", text)
	}
}

func TestLargeChangesAreCutOff(t *testing.T) {
	r := approved(t, map[string]string{"plugins/p.bas": "start\n"})
	r.write("plugins/p.bas", "start\n"+strings.Repeat("filler\n", 900)+"the end\n")
	short := r.look().Text(QuestionLines)
	if !strings.Contains(short, "901 lines added and 0 removed") || strings.Contains(short, "the end") ||
		!strings.Contains(short, "702 lines not shown here. To see more, run: igor -task "+r.id) || strings.Count(short, "\n") > QuestionLines+20 {
		t.Errorf("cut off:\n%.600s\n...\n%s", short, short[max(0, len(short)-200):])
	}
	if all := r.look().Text(AllLines); !strings.Contains(all, "+ the end\n") || strings.Contains(all, "not shown") {
		t.Error("asked for all of it, but not all was shown")
	}
}

func TestScriptsCannotDrawOnTheScreen(t *testing.T) {
	r := approved(t, map[string]string{"plugins/p.bas": "a\n"})
	r.write("plugins/p.bas", "a\x1b[2J\x07\r\nb\u202ec\nnext\rhidden\n"+strings.Repeat("x", 600)+"evil()\n")
	for _, kept := range []bool{true, false} {
		look := r.look()
		if !kept {
			look = Look(r.store, r.sb, r.id, "p", "0123456789abcdef", nil)
		}
		text := look.Text(QuestionLines)
		for _, c := range text {
			if c < 0x20 && c != '\n' || c == 0x7f || c == 0x202e {
				t.Errorf("character %q got through", c)
			}
		}
		if !strings.Contains(text, "a␛[2J␇␍\n") || !strings.Contains(text, "next␍hidden") || !strings.Contains(text, "THIS LINE GOES ON: 106 more characters") {
			t.Errorf("something was hidden:\n%s", text)
		}
		if kept == strings.Contains(text, "igor kept no copy") {
			t.Errorf("copy kept %v:\n%s", kept, text)
		}
	}
}

func TestWhoMadeTheChange(t *testing.T) {
	r := approved(t, map[string]string{"plugins/p.bas": "a\n"})
	job, _ := r.store.Enqueue(tasks.Work{Kind: tasks.KindPrompt, Title: "Improve it", Prompt: "x"}, "")
	set := func(status tasks.Status, sum string) {
		r.store.UpdateTask(job.ID, func(t *tasks.Task) error {
			t.Status, t.Finished, t.Wrote = status, time.Now(), []tasks.Written{{Path: "plugins/p.bas", Sum: sum}}
			if status == tasks.Running {
				t.Finished = time.Time{}
			}
			return nil
		})
	}
	by := func(known []tasks.Change) string {
		look := Look(r.store, r.sb, r.id, "p", r.fp, known)
		return r.store.By(look.Changes[0])
	}
	r.write("plugins/p.bas", "b\n")
	set(tasks.Running, "")
	if got := by(nil); got != "by task "+job.ID+" (Improve it), which is still running" {
		t.Error(got)
	}
	set(tasks.Done, plugin.Sum("b\n"))
	if got := by(nil); !strings.HasPrefix(got, "by task "+job.ID+" (Improve it), which ended on ") {
		t.Error(got)
	}
	// What was found out earlier outlives the task's record.
	known := r.look().Changes
	set(tasks.Done, "something else")
	if got := by(known); !strings.HasPrefix(got, "by task "+job.ID) {
		t.Error(got)
	}
	// Somebody has edited it since, so it is not what the task left.
	r.write("plugins/p.bas", "c\n")
	set(tasks.Done, plugin.Sum("b\n"))
	if got := by(known); !strings.HasPrefix(got, "by a chat or by hand") {
		t.Error(got)
	}
}
