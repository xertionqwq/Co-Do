package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/xertionqwq/co-do/backend/internal/storage"
)

type eventLog []storage.AgentEventRecord

func (l *eventLog) add(e storage.AgentEventRecord) int64 {
	e.ID = int64(len(*l) + 1)
	*l = append(*l, e)
	return e.ID
}

func (l *eventLog) user(run, actor, text string) {
	l.add(storage.AgentEventRecord{Kind: "user_message", RunID: run, ActorID: actor, Content: text})
}

func (l *eventLog) answer(run string, step int, text string) int64 {
	return l.add(storage.AgentEventRecord{Kind: "assistant_message", RunID: run, Step: step, Content: text})
}

func (l *eventLog) tool(run string, step int, call ToolCall, output string, ok bool) int64 {
	l.answer(run, step, "")
	e := storage.AgentEventRecord{Kind: "tool_call", RunID: run, Step: step, ToolName: call.Name, ToolCallID: "same", ToolArgsJSON: call.Arguments}
	l.add(e)
	e.Kind, e.ToolArgsJSON, e.Content, e.ToolOK = "tool_result", "", output, ok
	return l.add(e)
}

func (l *eventLog) anchor(run string, cut int64, body string) {
	p := summaryPlan{meta: compactionMeta{Version: 1, Trigger: "auto", CutoffEventID: cut, CompactedEvents: 3}}
	l.add(storage.AgentEventRecord{Kind: "compaction_summary", RunID: run, Role: "system", ActorID: "agent", Content: body, ToolArgsJSON: p.metaJSON()})
}

func TestReplayAcrossStepsAndHandoff(t *testing.T) {
	var log eventLog
	log.user("first", "a", "旧任务")
	first := log.answer("first", 1, "旧回答")
	log.user("broken", "b", "残缺轮")
	log.anchor("manual", first, "首份摘要")
	log.user("past", "c", "跨界任务")
	cut := log.tool("past", 1, readCall("x"), "旧正文", true)
	newer := log.tool("past", 2, readCall("y"), "新正文", true)
	log.anchor("past", cut, "轮内摘要")
	final := log.answer("past", 3, "最终回复")
	log.anchor("manual", newer-1, "半步")
	log.anchor("manual", 999, "未来")
	log.anchor("manual", first, "倒退")
	log.anchor("manual", final, "损坏")
	log[len(log)-1].ToolArgsJSON = `{"version":1,"version":2}`
	log.user("now", "a", "当前任务")
	x := execution{RunSpec: RunSpec{History: log, RunID: "now", MemberNames: map[string]string{"a": "甲", "b": "乙", "c": "丙"}}}
	h := x.replayHistory()
	m := h.messages(true)
	if h.cutoff != cut || h.summary != "轮内摘要" || len(m) != 8 || m[0].Content != systemPrompt ||
		m[1].RunID != "" || m[1].Role != "user" || !strings.Contains(m[1].Content, "list_drafts") || m[2].RunID != "" || m[2].Role != "assistant" ||
		!strings.Contains(m[3].Content, `speaker_changed_from="甲"`) || m[4].RunID != "past" || m[4].Step != 2 || m[5].ToolCallID != "same" ||
		m[5].resultID != newer || m[6].Content != "最终回复" || !strings.Contains(m[7].Content, `speaker_changed_from="丙"`) ||
		!strings.HasSuffix(m[7].Content, budgetReminder) || strings.Contains(h.messages(false)[7].Content, budgetReminder) {
		t.Fatal(m[1:])
	}
	log.anchor("manual", final, "完整摘要")
	log.tool("now", 1, readCall("z"), "已覆盖", true)
	last := log.tool("now", 2, readCall("y"), "保留", true)
	log.anchor("now", last-3, "当前轮内")
	x.History = log
	m = x.replayHistory().messages(true)
	if len(m) != 7 || unwrapUserInput(m[3].Content) != "当前任务" || m[4].Step != 2 || m[5].resultID != last || m[6].Content != budgetReminder {
		t.Fatal(m[1:])
	}
}

func TestAnchorRejectsMalformedMetadata(t *testing.T) {
	var l eventLog
	l.user("one", "a", "1")
	l.anchor("manual", l.answer("one", 1, "回复"), "有效")
	l.user("two", "b", "2")
	end := l.answer("two", 1, "回复")
	l.anchor("two", end, "损坏")
	last := l[len(l)-1]
	var m compactionMeta
	if m.decode(strings.Replace(last.ToolArgsJSON, `,"focus":""`, "", 1)) {
		t.Fatal("缺失 focus 仍被接受")
	}
	for _, bad := range []string{
		`{"version":2`, `{"version":1,"version":1`, `{"Version":1`, `{"version":1,"other":0`,
		`{"version":null`, `{"version":1,"focus":null`,
	} {
		l[len(l)-1].ToolArgsJSON = strings.Replace(last.ToolArgsJSON, `{"version":1`, bad, 1)
		x := execution{RunSpec: RunSpec{History: l}}
		if h := x.replayHistory(); h.summary != "有效" {
			t.Fatal(bad, h)
		}
	}
}

func TestMicroCompactHysteresisAndPairing(t *testing.T) {
	var l eventLog
	l.user("r", "a", "任务")
	large := strings.Repeat("x", 6000)
	read := l.tool("r", 1, readCall("a.txt"), "version: v7\nrange: lines 3-8 / total 9\n"+large, true)
	write := l.tool("r", 2, writeCall("a.txt", large, 7), "写入成功", true)
	failed := l.tool("r", 3, writeCall("b.txt", strings.Repeat("字", 180), 1), "失败", false)
	short := l.tool("r", 4, readCall("short"), large[:512], true)
	hot := l.tool("r", 5, readCall("hot"), large[:600], true)
	l.tool("r", 6, readCall("hot2"), large[:600], true)
	x := execution{RunSpec: RunSpec{History: l, RunID: "r"}}
	h := x.replayHistory()
	raw := x.messageTokens(h.messages(false)[1:]...)
	b := inputBudget{scale: 1, available: raw*100/70 + 1}
	if got := x.microCompact(h, b, false); got != raw || x.microCompactCutoffID != 0 {
		t.Fatal(got)
	}
	b.available = raw
	x.microCompact(h, b, false)
	m := h.messages(false)
	ids := visibleResults(m)
	if ids[read] || ids[write] || !ids[failed] || !ids[short] || !ids[hot] || !ids[hot+3] || x.microCompactCutoffID != write {
		t.Fatal(ids, x.microCompactCutoffID)
	}
	for _, part := range []string{"a.txt", "v7", "3-8", fmt.Sprint(len(l[read-1].Content))} {
		if !strings.Contains(m[3].Content, part) {
			t.Fatal(m[3])
		}
	}
	var args struct {
		Path, Content   string
		ExpectedVersion int
	}
	if json.Unmarshal([]byte(m[4].ToolCalls[0].Arguments), &args) != nil || args.Path != "a.txt" || args.ExpectedVersion != 7 || len(args.Content) > 128 ||
		strings.Contains(m[3].Content, "\n") || m[6].ToolCalls[0].Arguments != l[failed-2].ToolArgsJSON {
		t.Fatal(args)
	}
	h = x.replayHistory()
	if h.messages(false)[3].Content != l[read-1].Content {
		t.Fatal("改写账本")
	}
	b.available = raw * 10
	x.microCompact(h, b, false)
	if h.messages(false)[3].Content != m[3].Content || h.messages(false)[4].ToolCalls[0] != m[4].ToolCalls[0] {
		t.Fatal("已折叠前缀被展开")
	}
	other := execution{RunSpec: x.RunSpec}
	h = other.replayHistory()
	other.microCompact(h, b, false)
	if !visibleResults(h.messages(false))[write] {
		t.Fatal("跨运行污染")
	}
}

func TestFoldWriteStrictJSON(t *testing.T) {
	data := strings.Repeat("a", 513)
	for _, raw := range []string{
		`{"content":"` + data + `","content":"` + data + `"}`,
		`{"content":"` + data + `","CONTENT":null}`, `{"content":"` + data + `"} {}`,
		`{"content":true}`, `{"content":null}`, `{"content":["` + data + `"]}`, `{"content":"` + data[:512] + `"}`,
		`{"content":"` + strings.Repeat(`\u0061`, 512) + `"}`,
	} {
		if got, ok := foldedWrite(raw); ok || got != raw {
			t.Fatal(raw)
		}
	}
	if got, ok := foldedWrite(`{"content":"` + strings.Repeat(`\u0061`, 513) + `","nested":{"x":1}}`); !ok || !strings.Contains(got, `"nested":{"x":1}`) {
		t.Fatal(got)
	}
}

func TestTrimProtectsLatestWholeStep(t *testing.T) {
	var l eventLog
	l.user("old", "a", "旧")
	l.answer("old", 1, "旧答复")
	l.user("now", "b", "当前")
	l.tool("now", 1, readCall("a"), "早期", true)
	l.tool("now", 2, readCall("b"), "末步", true)
	x := execution{RunSpec: RunSpec{History: l, RunID: "now"}}
	for _, extra := range []int{0, -1} {
		h := x.replayHistory()
		m := h.messages(false)
		raw := x.messageTokens(m[1:]...)
		b := inputBudget{scale: 1, available: x.messageTokens(m[3], m[6], m[7]) + extra}
		got, err := x.trim(h, b, raw, false)
		if extra < 0 {
			if errorCode(err) != "CONTEXT_TOO_LONG" {
				t.Fatal(err)
			}
		} else if err != nil || len(got) != 4 || got[2].Step != 2 || got[3].Content != "末步" || len(visibleResults(got)) != 1 {
			t.Fatal(err, got)
		}
	}
}

func TestMicroCompactStopsAtLowWatermark(t *testing.T) {
	var l eventLog
	l.user("r", "a", "任务")
	first := l.tool("r", 1, ToolCall{Name: "list_files", Arguments: "{}"}, strings.Repeat("x", 12000), true)
	second := l.tool("r", 2, ToolCall{Name: "search_files", Arguments: `{"query":"x"}`}, strings.Repeat("y", 800), true)
	l.tool("r", 3, ToolCall{Name: "list_drafts", Arguments: "{}"}, "热区一", true)
	l.tool("r", 4, readCall("a"), "热区二", true)
	x := execution{RunSpec: RunSpec{History: l, RunID: "r"}}
	h := x.replayHistory()
	b := inputBudget{available: 4000, scale: 1}
	raw := x.microCompact(h, b, false)
	if raw > b.available*45/100 || x.microCompactCutoffID != first || !visibleResults(h.messages(false))[second] {
		t.Fatal(raw, x.microCompactCutoffID)
	}
}

func TestTrimMultiCallAndOversizeAnchor(t *testing.T) {
	var l eventLog
	l.user("prior", "a", "旧")
	cut := l.answer("prior", 1, "旧回复")
	l.anchor("manual", cut, strings.Repeat("长", 3000))
	l.user("r", "b", "当前")
	l.answer("r", 1, "")
	for _, id := range []string{"a", "b"} {
		l.add(storage.AgentEventRecord{Kind: "tool_call", RunID: "r", Step: 1, ToolName: "list_files", ToolCallID: id, ToolArgsJSON: "{}"})
	}
	for _, id := range []string{"b", "a"} {
		l.add(storage.AgentEventRecord{Kind: "tool_result", RunID: "r", Step: 1, ToolName: "list_files", ToolCallID: id, Content: "旧回执"})
	}
	last := l.tool("r", 2, readCall("a"), "唯一保留", true)
	m := croppedHistory(t, l, "r", nil, 4096)
	ids := visibleResults(m)
	if len(m) != 4 || len(ids) != 1 || !ids[last] || m[2].Step != 2 || m[3].ToolCallID != "same" || !strings.Contains(m[1].Content, "speaker_changed_from") {
		t.Fatal(m[1:])
	}
}
