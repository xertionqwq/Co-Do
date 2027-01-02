package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/xertionqwq/co-do/backend/internal/storage"
)

func steps(plan ...[]ToolCall) scriptedModel {
	return func(_ context.Context, req ChatRequest, _ func(StreamDelta)) (ChatResult, error) {
		step := 0
		for _, m := range req.Messages {
			if m.Role == "assistant" && m.RunID == req.RunID {
				step++
			}
		}
		if step >= len(plan) {
			return ChatResult{Content: "完成"}, nil
		}
		calls := append([]ToolCall(nil), plan[step]...)
		for i := range calls {
			calls[i].ID = fmt.Sprintf("%s_%d_%d", req.RunID, step, i)
		}
		return ChatResult{ToolCalls: calls}, nil
	}
}
func toolResults(t *testing.T, f *fixture, r storage.AgentRunRecord, want ...bool) []storage.AgentEventRecord {
	t.Helper()
	var results []storage.AgentEventRecord
	for _, frame := range f.hub.matching("agent.event") {
		e := frame["event"].(storage.AgentEventRecord)
		if e.RunID != r.ID || e.Kind != "tool_result" {
			continue
		}
		n := len(results)
		if n >= len(want) || e.ToolOK != want[n] {
			t.Fatalf("第 %d 个结果 %s = %t %s", n+1, e.ToolName, e.ToolOK, runePrefix(e.Content, 140))
		}
		results = append(results, e)
	}
	if len(results) != len(want) {
		t.Fatalf("结果数量 %d，期望 %d", len(results), len(want))
	}
	return results
}
func readCall(path string) ToolCall { return testCall("read_file", map[string]string{"path": path}) }
func writeCall(path, body string, v int) ToolCall {
	return testCall("write_file", map[string]any{"path": path, "content": body, "expectedVersion": v})
}

func TestVisibleReadsAndWrites(t *testing.T) {
	read := readCall("README.md")
	first := ToolCall{Name: "read_file", Arguments: `{"path":"readme.md","maxLines":1}`}
	last := ToolCall{Name: "read_file", Arguments: `{"path":"readme.md","startLine":2}`}
	write := writeCall("README.md", "整篇", 1)
	edit := editCall("README.md", 1, "甲", "乙")
	del := ToolCall{Name: "delete_file", Arguments: `{"path":"README.md","expectedVersion":1}`}
	add := writeCall("new.txt", "初稿", 0)
	next := writeCall("NEW.TXT", "续写", 0)
	for _, tc := range []struct {
		name  string
		plan  [][]ToolCall
		ok    []bool
		dedup []int
	}{
		{"首次连读与同一步盲写", [][]ToolCall{{read, read, write, edit}, {read}, {read}, {write}}, []bool{true, true, false, false, true, true, true}, []int{4, 5}},
		{"分页累计与同一步补读", [][]ToolCall{{first}, {last, write}, {read, write}}, []bool{true, true, false, true, true}, []int{3}},
		{"局部编辑不升级整读", [][]ToolCall{{first}, {edit}, {write}, {read}, {write}}, []bool{true, true, false, true, true}, nil},
		{"整读编辑保留等价证据", [][]ToolCall{{read}, {edit}, {write}}, []bool{true, true, true}, nil},
		{"失配后返回正文", [][]ToolCall{{read}, {editCall("README.md", 1, "不存在", "x"), read}, {read}}, []bool{true, false, true, true}, []int{3}},
		{"文本墓碑恢复", [][]ToolCall{{first, last}, {del}, {write}}, []bool{true, true, true, true}, nil},
		{"局部读取不能恢复", [][]ToolCall{{first}, {del}, {write}}, []bool{true, true, false}, nil},
		{"修改草稿后恢复原基线", [][]ToolCall{{read}, {edit}, {del}, {write}}, []bool{true, true, true, true}, nil},
		{"新增草稿等价证据", [][]ToolCall{{add, next}, {next}, {readCall("new.txt")}}, []bool{true, false, true, true}, nil},
		{"新增草稿删除清空", [][]ToolCall{{add}, {readCall("new.txt")}, {{Name: "delete_file", Arguments: `{"path":"new.txt","expectedVersion":0}`}}, {add, next}}, []bool{true, true, true, true, false}, nil},
		{"抵消后主目录重读", [][]ToolCall{{read}, {edit}, {editCall("README.md", 1, "乙", "甲")}, {write, read}}, []bool{true, true, true, false, true}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, steps(tc.plan...), Options{})
			r := f.wait(t, f.start(t, "修改"), "completed")
			results := toolResults(t, f, r, tc.ok...)
			if len(tc.dedup) > 0 && results[tc.dedup[0]].ID <= 0 {
				t.Fatal("缺少真实事件编号")
			}
			var got []int
			for i, e := range results {
				if strings.Contains(e.Content, dedupMessage) {
					got = append(got, i)
				}
			}
			if fmt.Sprint(got) != fmt.Sprint(tc.dedup) {
				t.Fatal(got, tc.dedup)
			}
		})
	}
}

func TestReadStateConcurrentLRU(t *testing.T) {
	var state readFileState
	fp := fileFingerprint{BaseVersion: 1, CurrentVersion: 1, ContentSHA256: "a"}
	put := func(session, key string, id int64) {
		trace := toolTrace{state: &state, session: session}
		trace.recordRead(key, fp, 1, 3, 3)
		trace.bind(id)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 300 {
				key := fmt.Sprintf("p%d", j%70)
				put("same", key, int64(i+1))
				trace := toolTrace{state: &state, session: "same", visible: visibleEventIDs{1: true}}
				trace.evidence(key, fp, 1, 2)
				state.invalidateDedup("same", key)
				if j%3 == 0 {
					state.forget("same", key)
				}
			}
		})
	}
	wg.Wait()
	for i := range 64 {
		put("a", fmt.Sprint(i), 1)
	}
	put("a", "0", 1)
	put("a", "X", 1)
	if state.lookup("a", "x", false) == nil || state.lookup("a", "1", false) != nil || state.sessions.get("a", 0).order.Len() != 64 {
		t.Fatal("路径 LRU 淘汰异常")
	}
	for i := range 255 {
		put(fmt.Sprint(i), "x", 2)
	}
	tr := toolTrace{state: &state, session: "a", visible: visibleEventIDs{1: true}}
	if !tr.evidence("X", fp, 1, 3).full {
		t.Fatal("会话读取被污染")
	}
	put("new", "x", 1)
	if state.sessions.order.Len() != 256 || state.lookup("0", "x", false) != nil || state.lookup("a", "x", false) == nil {
		t.Fatal("会话 LRU 淘汰异常")
	}
}

func TestCoverageRequiresVisibleCompleteLines(t *testing.T) {
	var state readFileState
	fp := fileFingerprint{ContentSHA256: "test", BaseVersion: 1, CurrentVersion: 1}
	tr := toolTrace{state: &state, session: "s", visible: visibleEventIDs{1: true, 2: true, 3: true}}
	for i, r := range [][2]int{{3, 3}, {1, 1}, {2, 2}} {
		tr.recordRead("p", fp, r[0], r[1], 3)
		if tr.evidence("p", fp, 1, 3).full {
			t.Fatal("未落库或存在缺口")
		}
		tr.bind(int64(i + 1))
	}
	tr.recordRead("p", fp, 2, 2, 3)
	tr.bind(4)
	if !tr.evidence("p", fp, 1, 3).full || !tr.evidence("p", fp, 1, 3).dedup {
		t.Fatal("局部读降级")
	}
	changed := fp
	changed.CurrentVersion++
	if tr.evidence("p", changed, 1, 1).any {
		t.Fatal("主目录版本变化")
	}
	delete(tr.visible, 3)
	if tr.evidence("p", fp, 1, 3).full || tr.evidence("p", fp, 1, 3).dedup {
		t.Fatal("缺口误判")
	}
}

func TestReadTruncationAndStale(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	r := f.draftRun(t)
	g := runTools{access: &runAccess{service: f.Service, run: r, runCtx: t.Context()}, specs: fileTools()}
	ids := visibleEventIDs{}
	invoke := func(c ToolCall, ok bool) string {
		t.Helper()
		out, err, tr := g.forStep(ids)(t.Context(), c)
		if (err == nil) != ok || !ok && !isExpected(err) {
			t.Fatal(c.Name, err)
		}
		if tr.bind != nil {
			id := int64(len(ids) + 1)
			tr.bind(id)
			ids[id] = true
		}
		return out
	}
	if err := os.WriteFile(filepath.Join(f.dir, "long.txt"), []byte("a\n"+strings.Repeat("b", 16000)+"\n"+strings.Repeat("c", 2000)), 0600); err != nil {
		t.Fatal(err)
	}
	if out := invoke(readCall("long.txt"), true); !strings.Contains(out, "第 3 行未完整") {
		t.Fatal(len(out))
	}
	invoke(writeCall("long.txt", "x", 1), false)
	if out := invoke(ToolCall{Name: "read_file", Arguments: `{"path":"long.txt","startLine":3}`}, true); !strings.Contains(out, "3: c") {
		t.Fatal(out)
	}
	invoke(writeCall("long.txt", "x", 1), true)
	invoke(readCall("long.txt"), true)
	if err := os.WriteFile(filepath.Join(f.dir, "long.txt"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if out := invoke(readCall("long.txt"), true); !strings.Contains(out, "stale") || !strings.Contains(out, "1: x") {
			t.Fatal(out)
		}
	}
	invoke(writeCall("long.txt", "y", 1), false)
}

type rejectResult struct{ EventSink }

func (rejectResult) RecordToolResult(context.Context, int, ToolCall, string, bool) (storage.AgentEventRecord, error) {
	return storage.AgentEventRecord{ID: 88}, errors.New("未落库")
}
func TestRecordFailureDoesNotBind(t *testing.T) {
	runner := runnerFunc(func(ctx context.Context, s RunSpec, sink EventSink) RunOutcome {
		return (NativeRunner{}).Run(ctx, s, rejectResult{sink})
	})
	f := setup(t, steps([]ToolCall{readCall("README.md")}), Options{Runner: runner})
	r := f.wait(t, f.start(t, "读取"), "failed")
	if r.ErrorCode != "INTERNAL_ERROR" || f.reads.lookup(r.SessionID, "README.md", false) != nil {
		t.Fatal(r)
	}
}

func TestHistoryCropRemovesReadProof(t *testing.T) {
	var step int
	client := scriptedModel(func(_ context.Context, req ChatRequest, _ func(StreamDelta)) (ChatResult, error) {
		step++
		switch step {
		case 1:
			return steps([]ToolCall{readCall("README.md")})(t.Context(), req, nil)
		case 2:
			return ChatResult{Content: strings.Repeat("a", 40000)}, nil
		case 3:
			if len(req.Messages) != 2 {
				t.Error("超预算历史未裁剪")
			}
			return steps([]ToolCall{writeCall("README.md", "覆盖", 1), readCall("README.md")})(t.Context(), req, nil)
		default:
			return ChatResult{Content: "完成"}, nil
		}
	})
	models := singleModel(client)
	models.profiles[0].ContextWindow = 12000
	f := setup(t, client, Options{Resolver: models})
	f.wait(t, f.start(t, "读取"), "completed")
	r := f.wait(t, f.start(t, "覆盖"), "completed")
	results := toolResults(t, f, r, false, true)
	if !strings.Contains(results[1].Content, "共享资料甲") {
		t.Fatal(results)
	}
}

func TestSingleLineFragmentCannotAuthorizeOverwrite(t *testing.T) {
	read := readCall("long.txt")
	f := setup(t, steps([]ToolCall{read}, []ToolCall{read, writeCall("long.txt", "x", 1), editCall("long.txt", 1, "唯一", "新")}), Options{})
	if err := os.WriteFile(filepath.Join(f.dir, "long.txt"), []byte("唯一"+strings.Repeat("x", 17000)), 0600); err != nil {
		t.Fatal(err)
	}
	results := toolResults(t, f, f.wait(t, f.start(t, "局部修改"), "completed"), true, true, false, true)
	for _, e := range results[:2] {
		if !strings.Contains(e.Content, "单行超过 16 KiB") {
			t.Fatal(len(e.Content))
		}
	}
}

func TestEmptyFileVisibility(t *testing.T) {
	read := readCall("empty.txt")
	f := setup(t, steps([]ToolCall{read}, []ToolCall{read, writeCall("empty.txt", "x", 1)}), Options{})
	if err := os.WriteFile(filepath.Join(f.dir, "empty.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	results := toolResults(t, f, f.wait(t, f.start(t, "填写"), "completed"), true, true, true)
	if !strings.Contains(results[1].Content, dedupMessage) {
		t.Fatal(results)
	}
}

func TestCompactionRevokesWriteAndEditProofs(t *testing.T) {
	for _, mode := range []string{"read", "write", "read-edit", "write-edit"} {
		t.Run(mode, func(t *testing.T) {
			const window = 12000
			x := execution{RunSpec: RunSpec{Model: AgentModelProfile{ContextWindow: window}}}
			b := x.budget(ChatMessage{Role: "system", Content: systemPrompt}, fileTools())
			body := "唯一" + strings.Repeat("x", b.available*23/10)
			name, v := "long.txt", 1
			first := readCall(name)
			if strings.HasPrefix(mode, "write") {
				v = 0
				first = writeCall(name, body, v)
			}
			list := ToolCall{Name: "list_drafts", Arguments: "{}"}
			second := list
			if strings.HasSuffix(mode, "edit") {
				second = editCall(name, v, "唯一", "新的")
			}
			overwrite := writeCall(name, "已重读", v)
			plan := steps([]ToolCall{first}, []ToolCall{second}, []ToolCall{list}, []ToolCall{overwrite, readCall(name)}, []ToolCall{overwrite})
			client := scriptedModel(func(ctx context.Context, req ChatRequest, emit func(StreamDelta)) (ChatResult, error) {
				if req.Purpose != "" {
					t.Error("本用例只应触发 L1")
					return ChatResult{}, errStream
				}
				if len(req.Messages) == 8 {
					if req.Messages[3].resultID != 0 || !strings.Contains(req.Messages[2].ToolCalls[0].Arguments+req.Messages[3].Content, "已折叠") {
						t.Error("未同步收回旧回执")
					}
				}
				return plan(ctx, req, emit)
			})
			c := singleModel(client)
			c.profiles[0].ContextWindow = window
			f := setup(t, client, Options{Resolver: c})
			if v == 1 {
				if err := os.WriteFile(filepath.Join(f.dir, name), []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			r := f.wait(t, f.start(t, "修改"), "completed")
			results := toolResults(t, f, r, true, true, true, false, true, true)
			if !strings.Contains(results[3].Content, "完整读全") || !strings.Contains(results[4].Content, "xxxxxxxx") || strings.Contains(results[4].Content, dedupMessage) {
				t.Fatal(results[3].Content)
			}
		})
	}
}

func TestEditProofRequiresEntireSourceChain(t *testing.T) {
	var state readFileState
	p := state.lookup("session", "a", true)
	p.write = writeProof{FullRead: true, EventID: 4, Sources: []int64{1, 2, 3}}
	trace := toolTrace{session: "session", state: &state, visible: visibleEventIDs{1: true, 2: true, 3: true, 4: true}}
	if !trace.evidence("a", p.fingerprint, 1, 1).full {
		t.Fatal("完整链失效")
	}
	for id := int64(1); id <= 4; id++ {
		delete(trace.visible, id)
		if trace.evidence("a", p.fingerprint, 1, 1).full {
			t.Fatal("缺失来源仍可整写", id)
		}
		trace.visible[id] = true
	}
}

func deleteCall(path string, version int) ToolCall {
	args, _ := json.Marshal(map[string]any{"path": path, "expectedVersion": version})
	return ToolCall{Name: "delete_file", Arguments: string(args)}
}

func numberedCalls(step int, calls ...ToolCall) []ToolCall {
	for i := range calls {
		calls[i].ID = fmt.Sprintf("call_%d_%d", step, i+1)
	}
	return calls
}

func TestDeleteV0DraftRequiresVisibleFullRead(t *testing.T) {
	ctx := t.Context()

	t.Run("压缩后盲删及先删后建绕过均被L1拦截", func(t *testing.T) {
		var turn int
		client := scriptedModel(func(ctx context.Context, req ChatRequest, emit func(StreamDelta)) (ChatResult, error) {
			if req.Purpose == "compaction" {
				return ChatResult{Content: "目标：保留草稿。\n结论：已建 draft.md。\n<identifiers>\ndraft.md v0\n</identifiers>", FinishReason: "stop"}, nil
			}
			turn++
			switch turn {
			case 1:
				return ChatResult{ToolCalls: numberedCalls(turn, writeCall("draft.md", "原始草稿第一行\n原始草稿第二行", 0)), FinishReason: "tool_calls"}, nil
			case 2:
				return ChatResult{Content: "已创建初稿", FinishReason: "stop"}, nil
			case 3:
				// 压缩后同一步尝试先删再建，两条调用都应被门控拒绝（L1），不得绕过覆盖原稿。
				return ChatResult{ToolCalls: numberedCalls(turn, deleteCall("draft.md", 0), writeCall("draft.md", "盲写覆盖", 0)), FinishReason: "tool_calls"}, nil
			default:
				return ChatResult{Content: "已停止盲删重建", FinishReason: "stop"}, nil
			}
		})
		f := setup(t, client, Options{})
		f.wait(t, f.start(t, "新建草稿"), "completed")

		compacted, err := f.CompactSession(ctx, CompactSessionInput{SessionID: f.session.ID, Operator: "zhangsan"})
		if err != nil || !compacted.Compacted || compacted.Run == nil {
			t.Fatalf("手动压缩失败: %+v, err=%v", compacted, err)
		}
		f.wait(t, *compacted.Run, "completed")

		r2 := f.wait(t, f.start(t, "覆盖草稿"), "completed")
		results := toolResults(t, f, r2, false, false)
		if !strings.Contains(results[0].Content, "删除已有新增草稿前须先用 read_file 完整读全") {
			t.Fatalf("删除提示异常: %s", results[0].Content)
		}
		if !strings.Contains(results[1].Content, "完整读全") {
			t.Fatalf("覆写提示异常: %s", results[1].Content)
		}
		snap, err := f.ListChangesets(ctx, f.session.ID)
		if err != nil || snap.Pending == nil || len(snap.Pending.Items) != 1 || snap.Pending.Items[0].Path != "draft.md" {
			t.Fatalf("原草稿被误删或损坏: %+v, err=%v", snap.Pending, err)
		}
		raw, err := f.files.AgentSnapshot(snap.Pending.Items[0].DraftSHA256, snap.Pending.Items[0].DraftSizeBytes)
		if err != nil || string(raw) != "原始草稿第一行\n原始草稿第二行" {
			t.Fatalf("原草稿内容被篡改: %q, err=%v", string(raw), err)
		}
	})

	t.Run("同一步读删被拒，完整读全后下一步合法抵消且不影响主目录与二进制标删", func(t *testing.T) {
		var turn int
		client := scriptedModel(func(ctx context.Context, req ChatRequest, emit func(StreamDelta)) (ChatResult, error) {
			if req.Purpose == "compaction" {
				return ChatResult{Content: "目标：验证删除门控。\n结论：已建多行草稿。\n<identifiers>\ndraft.md v0\n</identifiers>", FinishReason: "stop"}, nil
			}
			turn++
			switch turn {
			case 1:
				return ChatResult{ToolCalls: numberedCalls(turn, writeCall("draft.md", "第一行\n第二行", 0)), FinishReason: "tool_calls"}, nil
			case 2:
				return ChatResult{Content: "初稿完成", FinishReason: "stop"}, nil
			case 3:
				// 同一步首次读取 + 删除：首次读取本步尚不可见，删除必须被拒。
				return ChatResult{ToolCalls: numberedCalls(turn, readCall("draft.md"), deleteCall("draft.md", 0)), FinishReason: "tool_calls"}, nil
			case 4:
				// 上一步已完整读全 draft.md，本步合法删除应成功抵消 v0 新增草稿；同时直接标删主目录文本和二进制文件不受影响。
				return ChatResult{ToolCalls: numberedCalls(turn, deleteCall("draft.md", 0), deleteCall("README.md", 1), deleteCall("data.bin", 1)), FinishReason: "tool_calls"}, nil
			default:
				return ChatResult{Content: "清理完成", FinishReason: "stop"}, nil
			}
		})
		f := setup(t, client, Options{})
		if err := os.WriteFile(filepath.Join(f.dir, "data.bin"), []byte("a\x00b"), 0600); err != nil {
			t.Fatal(err)
		}
		f.wait(t, f.start(t, "创建多行草稿"), "completed")

		compacted, err := f.CompactSession(ctx, CompactSessionInput{SessionID: f.session.ID, Operator: "zhangsan"})
		if err != nil || !compacted.Compacted || compacted.Run == nil {
			t.Fatalf("手动压缩失败: %+v, err=%v", compacted, err)
		}
		f.wait(t, *compacted.Run, "completed")

		r2 := f.wait(t, f.start(t, "读全后删除"), "completed")
		results := toolResults(t, f, r2, true, false, true, true, true)
		if !strings.Contains(results[1].Content, "完整读全") {
			t.Fatalf("同一步读删应被拒: %q", results[1].Content)
		}
		if results[2].Content != "净变更已抵消，已移除草稿 draft.md" {
			t.Fatalf("合法删除未抵消 v0 草稿: %q", results[2].Content)
		}
		if results[3].Content != "已在草稿中标记删除 README.md" || results[4].Content != "已在草稿中标记删除 data.bin" {
			t.Fatalf("主目录文件或二进制标删受误伤: %q / %q", results[3].Content, results[4].Content)
		}
		snap, err := f.ListChangesets(ctx, f.session.ID)
		if err != nil || snap.Pending == nil || len(snap.Pending.Items) != 2 {
			t.Fatalf("最终待审集应仅剩 README.md 与 data.bin 两条标删: %+v, err=%v", snap.Pending, err)
		}
		for _, item := range snap.Pending.Items {
			if item.Path == "draft.md" {
				t.Fatalf("draft.md 应已抵消移除: %+v", snap.Pending.Items)
			}
		}
	})

	t.Run("仅局部读v0草稿不可删除，分页读全后下一步可合法抵消", func(t *testing.T) {
		var turn int
		readPartial := func() ToolCall {
			args, _ := json.Marshal(map[string]any{"path": "draft.md", "startLine": 1, "maxLines": 1})
			return ToolCall{Name: "read_file", Arguments: string(args)}
		}
		readRest := func() ToolCall {
			args, _ := json.Marshal(map[string]any{"path": "draft.md", "startLine": 2})
			return ToolCall{Name: "read_file", Arguments: string(args)}
		}
		client := scriptedModel(func(ctx context.Context, req ChatRequest, emit func(StreamDelta)) (ChatResult, error) {
			if req.Purpose == "compaction" {
				return ChatResult{Content: "目标：验证分页读全删除。\n结论：已建两行草稿。\n<identifiers>\ndraft.md v0\n</identifiers>", FinishReason: "stop"}, nil
			}
			turn++
			switch turn {
			case 1:
				return ChatResult{ToolCalls: numberedCalls(turn, writeCall("draft.md", "第一行\n第二行", 0)), FinishReason: "tool_calls"}, nil
			case 2:
				return ChatResult{Content: "初稿完成", FinishReason: "stop"}, nil
			case 3:
				return ChatResult{ToolCalls: numberedCalls(turn, readPartial()), FinishReason: "tool_calls"}, nil
			case 4:
				// 仅读了第 1 行，尝试删除应被拒，随后续读第 2 行补全证据（新读进展同时清零 L2 重复计数）。
				return ChatResult{ToolCalls: numberedCalls(turn, deleteCall("draft.md", 0), readRest()), FinishReason: "tool_calls"}, nil
			case 5:
				return ChatResult{ToolCalls: numberedCalls(turn, deleteCall("draft.md", 0)), FinishReason: "tool_calls"}, nil
			default:
				return ChatResult{Content: "已抵消", FinishReason: "stop"}, nil
			}
		})
		f := setup(t, client, Options{})
		f.wait(t, f.start(t, "创建两行草稿"), "completed")

		compacted, err := f.CompactSession(ctx, CompactSessionInput{SessionID: f.session.ID, Operator: "zhangsan"})
		if err != nil || !compacted.Compacted || compacted.Run == nil {
			t.Fatalf("手动压缩失败: %+v, err=%v", compacted, err)
		}
		f.wait(t, *compacted.Run, "completed")

		r2 := f.wait(t, f.start(t, "分页读后删除"), "completed")
		results := toolResults(t, f, r2, true, false, true, true)
		if !strings.Contains(results[1].Content, "完整读全") {
			t.Fatalf("局部读删除应被拒: %q", results[1].Content)
		}
		if results[3].Content != "净变更已抵消，已移除草稿 draft.md" {
			t.Fatalf("分页读全后合法删除失败: %q", results[3].Content)
		}
		snap, err := f.ListChangesets(ctx, f.session.ID)
		if err != nil || snap.Pending != nil {
			t.Fatalf("草稿应已全部抵消清空: %+v, err=%v", snap.Pending, err)
		}
	})
}
