package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

func testCall(name string, args any) ToolCall {
	raw, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}
	return ToolCall{Name: name, Arguments: string(raw)}
}

func editCall(path string, v int, pairs ...string) ToolCall {
	var edits []map[string]string
	for i := 0; i < len(pairs); i += 2 {
		edits = append(edits, map[string]string{"oldText": pairs[i], "newText": pairs[i+1]})
	}
	return testCall("edit_file", map[string]any{"path": path, "expectedVersion": v, "edits": edits})
}

func TestStrictEditParameters(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	r := f.draftRun(t)
	call := func(raw string) error {
		_, err := f.executeTool(t.Context(), r.SessionID, r.ID, r.TriggeredBy, ToolCall{Name: "edit_file", Arguments: raw})
		return err
	}
	const prefix = `{"path":"README.md","expectedVersion":1,"edits":`
	const valid = `{"oldText":"第二行","newText":""}`
	for _, bad := range []string{
		"null", "[]", "{}", "[null]", "[" + strings.Repeat(valid+",", 20) + valid + "]",
		`[{"oldText":"","newText":"x"}]`, `[{"oldText":"a"}]`, `[{"newText":""}]`,
		`[{"oldText":null,"newText":"x"}]`, `[{"oldText":"x","newText":null}]`,
		`[{"OldText":"a","newText":"b"}]`, `[{"oldText":"a","newtext":"b"}]`,
		`[{"oldText":"a","newText":"b","extra":0}]`, `[{"oldText":"a","newText":"b","new\u0054ext":""}]`,
		`[{"oldText":"a","newText":"\ud800"}]`, `[{"oldText":"\udc01","newText":""}]`,
		`[{"oldText":"\ud800x\udc00","newText":""}]`, `[{"oldText":"第二行","newText":"\u0000"}]`,
	} {
		if err := call(prefix + bad + "}"); !errors.Is(err, errArgs) || isExpected(err) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	raw := prefix + "[" + valid + "]}"
	for _, bad := range []string{strings.Replace(raw, "edits", "Edits", 1), strings.Replace(raw, "path", "Path", 1), strings.Replace(raw, "README.md", `\ud800`, 1)} {
		if err := call(bad); !errors.Is(err, errArgs) {
			t.Error(bad, err)
		}
	}
	if !validObject(prefix+"[null]}") || !validSurrogates(`"\ud83d\ude00\\ud800"`) {
		t.Fatal("历史校验或合法转义被误拒")
	}
	if err := call(raw); err != nil {
		t.Fatal(err)
	}
}

func TestEditAnchorsAndLineEndings(t *testing.T) {
	for _, tc := range []struct {
		body, old, next, want string
		fail                  bool
	}{
		{"aaa", "aa", "b", "", true}, {"a", "a", "a", "", true}, {"abc", "x", "b", "", true},
		{"a\r\nb\r\n", "a", "z\nx\r\ny", "z\r\nx\r\ny\r\nb\r\n", false},
		{"a\r\nb\r\n\r\nc", "a\nb", "x\ny", "x\r\ny\r\n\r\nc", false},
		{"a\r\nb", "\nb", "x", "", true}, {"a\r\nb", "a\r", "x", "", true},
		{"a\r\nb", "a\r\n", "x\n", "x\r\nb", false},
		{"a\r\na\r\na", "a\na", "x", "", true},
		{"a\r\nb\n", "a\nb", "x", "", true}, {"a\r\nb\n", "b", "x\ny", "a\r\nx\ny\n", false},
		{"a\n\nb", "b", "", "a\n\n", false},
	} {
		got, err := applyEdits(tc.body, []textEdit{{tc.old, &tc.next}})
		if tc.fail != isExpected(err) || got != tc.want || !tc.fail && err != nil {
			t.Errorf("%q -> %q %v", tc.body, got, err)
		}
	}
	huge := strings.Repeat("a", filesvc.MaxAgentTextBytes+1)
	if _, err := applyEdits("X", []textEdit{{"X", &huge}}); !errors.Is(err, errArgs) {
		t.Fatal(err)
	}
}

func TestEditBatchReceipts(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	r := f.draftRun(t)
	edit := func(want string, pairs ...string) {
		t.Helper()
		out, err := f.executeTool(t.Context(), r.SessionID, r.ID, r.TriggeredBy, editCall("README.md", 1, pairs...))
		if want == "" && !isExpected(err) || want != "" && (err != nil || !strings.Contains(out, want)) {
			t.Fatal(out, err)
		}
	}
	edit("", "甲", "乙", "不存在", "丙")
	edit("unchanged", "甲", "乙", "乙", "甲")
	if snap, err := f.ListChangesets(t.Context(), r.SessionID); err != nil || snap.Pending != nil {
		t.Fatal(snap, err)
	}
	edit("updated README.md (version: v1) +1/-1", "甲", "乙", "乙", "丙")
	edit("unchanged", "丙", "丁", "丁", "丙")
	edit("reduced", "丙", "甲")
	if len(f.hub.matching("agent.changeset.updated")) != 2 {
		t.Fatal("无变化不应广播")
	}
	edit("行数统计超限", "甲", strings.Repeat("a\n", 4001))
	out, err := f.executeTool(t.Context(), r.SessionID, r.ID, r.TriggeredBy, ToolCall{Name: "list_drafts"})
	if err != nil || !strings.Contains(out, "行数统计超限") || strings.Contains(out, "+0/-0") {
		t.Fatal(out, err)
	}
}

type pausePut struct {
	FileManager
	ready, resume chan struct{}
}

func (p *pausePut) PutAgentText(name, body string) (string, string, error) {
	if body == "竞争写入" {
		close(p.ready)
		<-p.resume
	}
	return p.FileManager.PutAgentText(name, body)
}
func TestEditConcurrentSnapshot(t *testing.T) {
	for _, target := range []string{"草稿", "主目录"} {
		t.Run(target, func(t *testing.T) {
			f := setup(t, NewMockClient(), Options{})
			r := f.draftRun(t)
			if err := f.change(t, r, "README.md", 1, "初稿"); err != nil {
				t.Fatal(err)
			}
			fs := f.files.(*filesvc.Service)
			p := &pausePut{fs, make(chan struct{}), make(chan struct{})}
			f.files = p
			result := make(chan error, 1)
			go func() {
				_, err := f.executeTool(t.Context(), r.SessionID, r.ID, r.TriggeredBy, editCall("README.md", 1, "初稿", "竞争写入"))
				result <- err
			}()
			select {
			case <-p.ready:
			case err := <-result:
				t.Fatal(err)
			}
			want := storage.ErrChangesetRevisionMismatch
			var err error
			if target == "主目录" {
				_, _, err = fs.SaveText(t.Context(), filesvc.SaveTextInput{Path: "README.md", ExpectedVersion: 1, Content: "他人提交", Operator: "lisi"})
				want = storage.ErrDraftStale
			} else {
				err = f.change(t, r, "README.md", 1, "另一个草稿")
			}
			close(p.resume)
			if got := <-result; err != nil || !errors.Is(got, want) || !isExpected(got) {
				t.Fatal(got, err)
			}
			read, err := f.readFile(t.Context(), r.SessionID, "README.md", 1, 1)
			if err != nil || strings.Contains(read, "竞争写入") || target == "草稿" && !strings.Contains(read, "另一个草稿") {
				t.Fatal(read, err)
			}
			if target == "主目录" {
				for _, args := range [][]string{nil, {"新文本"}} {
					if err := f.change(t, r, "README.md", 1, args...); !errors.Is(err, storage.ErrDraftStale) {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

func TestReadPageBoundaries(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	for i, tc := range []struct {
		body         string
		start, count int
		want         string
	}{
		{"", 1, 1, "range: empty file (0 bytes)\n"},
		{"\n", 1, 1, "range: lines 1-1 / total 1 (1 bytes, trailing_newline=true)\n1: \n"},
		{"a\r\n\r\nb", 1, math.MaxInt, "total 3 (6 bytes, trailing_newline=false)\n1: a\r\n2: \r\n3: b\n"},
		{"a\n\nb\n", 1, 2, "maxLines 截断，剩余 1 行，请用 startLine=3"},
		{"a\nb", 2, math.MaxInt, "lines 2-2 / total 2"},
		{"x", math.MaxInt, math.MaxInt, "越界"},
		{strings.Repeat("界", 90000), 1, math.MaxInt, "单行超过 16 KiB"},
		{"a\n" + strings.Repeat("界", 9000), 1, math.MaxInt, "第 2 行未完整返回，请用 startLine=2"},
	} {
		name := fmt.Sprintf("%d.txt", i)
		if err := os.WriteFile(filepath.Join(f.dir, name), []byte(tc.body), 0600); err != nil {
			t.Fatal(err)
		}
		out, err := f.readFile(t.Context(), f.session.ID, name, tc.start, tc.count)
		if err != nil || !strings.Contains(out, tc.want) || len(out) > maxReadBytes || !utf8.ValidString(out) {
			t.Fatal(i, len(out), runePrefix(out, 150), err)
		}
	}
	// 精确填满行间截断时的预算。
	const header = "version: v1\n"
	const meta = "range: lines 1-1 / total 2 (17200 bytes, trailing_newline=false)\n"
	const tail = "[16 KiB 行间截断，请用 startLine=2 续读]\n"
	n := maxReadBytes - len(header+meta+"1: \n"+tail)
	body := strings.Repeat("x", n) + "\n" + strings.Repeat("y", 17200-n-1)
	out, complete := formatPage(header, body, 1, 2, 2)
	if complete != 1 || len(out) != maxReadBytes || !strings.HasSuffix(out, tail) {
		t.Fatal(complete, len(out), out[len(out)-100:])
	}
}

func TestOverlayDirectoryAndDraftListing(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	r := f.draftRun(t)
	call := func(c ToolCall) (string, error) {
		return f.executeTool(t.Context(), r.SessionID, r.ID, r.TriggeredBy, c)
	}
	for i := range 201 {
		if err := os.Mkdir(filepath.Join(f.dir, fmt.Sprintf("a%03d", i)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"z/f.txt", "zz/f.txt"} {
		if err := f.change(t, r, p, 0, "draft"); err != nil {
			t.Fatal(err)
		}
	}
	list, err := call(ToolCall{Name: "list_files", Arguments: `{"dir":"Z/"}`})
	if err != nil || !strings.Contains(list, "z/f.txt") || strings.Contains(list, "zz/") || strings.Contains(list, "截断") {
		t.Fatal(list, err)
	}
	for _, dir := range []string{"missing", "README.md", "z/f.txt", ".git", ".."} {
		if _, err := call(testCall("list_files", map[string]string{"dir": dir})); err == nil || isExpected(err) == strings.HasPrefix(dir, ".") {
			t.Fatal(dir, err)
		}
	}
	if err := f.change(t, r, "README.md", 1, "draft"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "README.md"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	for i := range 31 {
		_, err := call(testCall("write_file", map[string]any{"path": fmt.Sprintf("zz/%d", i), "content": "x", "expectedVersion": 0, "summary": strings.Repeat("摘", 500)}))
		if err != nil {
			t.Fatal(err)
		}
	}
	out, err := call(ToolCall{Name: "list_drafts"})
	if err != nil || len(out) > maxReadBytes || !utf8.ValidString(out) || !strings.Contains(out, "README.md modify v1 +1/-2 stale=true") || !strings.Contains(out, "摘要已截断") || !strings.Contains(out, "清单已截断") {
		t.Fatal(runePrefix(out, 180), err)
	}
}
