package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

// 在真实客户端编码前检查 Runner 发来的请求，再走完整 HTTP 链路。
type promptClient struct {
	*OpenAICompatClient
	t    *testing.T
	want string
}

func (c promptClient) StreamChat(ctx context.Context, req ChatRequest, emit func(StreamDelta)) (ChatResult, error) {
	if len(req.Messages) == 0 || req.Messages[0].Role != "system" || req.Messages[0].Content != c.want {
		c.t.Errorf("Run %s 的系统消息漂移", req.RunID)
	}
	if m := c.encodeMessages(req); len(m) == 0 || m[0].Role != "system" || m[0].Content != c.want {
		c.t.Errorf("Run %s 编码后的系统消息漂移", req.RunID)
	}
	return c.OpenAICompatClient.StreamChat(ctx, req, emit)
}

func TestSystemPromptAcrossRuns(t *testing.T) {
	want := buildSystemPrompt()
	if want == "" || want != systemPrompt || strings.Contains(want, "`") {
		t.Fatal("系统提示词应为无反引号的静态正文")
	}
	for _, word := range []string{"优先用 edit_file", "maxLines", "startLine", "仅在用户明确要求时使用 Emoji", "汇总收尾", "stale", "speaker_changed_from", "<codo_user_input>", "删除已有新增草稿前须先在当前上下文完整读全"} {
		if !strings.Contains(want, word) {
			t.Fatal("系统提示词缺少", word)
		}
	}
	specs := fileTools()
	for _, spec := range specs {
		if !strings.Contains(want, spec.Name) {
			t.Fatal("缺少工具说明", spec.Name)
		}
	}
	var calls atomic.Int32
	handler := func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model    string
			Messages []wireMessage
			Tools    []struct {
				Type     string
				Function json.RawMessage
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		m := body.Messages
		if len(m) < 2 || m[0].Role != "system" || m[0].Content != want {
			t.Error("HTTP 请求系统消息漂移")
			return
		}
		if len(body.Tools) != len(specs) {
			t.Error("工具数量不符")
			return
		}
		for i, spec := range specs {
			raw, err := json.Marshal(spec)
			if err != nil || body.Tools[i].Type != "function" || !bytes.Equal(body.Tools[i].Function, raw) {
				t.Errorf("HTTP 工具定义不符 %s: %s", spec.Name, body.Tools[i].Function)
			}
		}
		last := m[len(m)-1]
		switch calls.Add(1) {
		case 1:
			io.WriteString(w, toolFrame)
			return
		case 2:
			if last.Role != "tool" || !strings.Contains(last.Content, "README.md") {
				t.Error("未收到列表结果")
			}
			io.WriteString(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"write1","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"draft.md\",\"content\":\"初稿\",\"expectedVersion\":0}"}}]},"finish_reason":"tool_calls"}]}

`+doneFrame)
			return
		case 3:
			if last.Role != "tool" || !strings.Contains(last.Content, "version: v0 (draft)") {
				t.Error("未收到新增草稿结果", last)
			}
		case 4:
			if last.Role != "user" || unwrapUserInput(last.Content) != "继续" || len(m) < 8 {
				t.Error("缺少连续轮次历史")
			}
		case 5:
			if last.Role != "user" || !strings.Contains(last.Content, `actor_id="lisi"`) || !strings.Contains(last.Content, `speaker_changed_from="张三"`) {
				t.Error("缺少换人标记", last)
			}
		case 6:
			if body.Model != "second" || strings.Contains(last.Content, "speaker_changed_from=") {
				t.Error("切模型后会话状态错误", body.Model, last)
			}
		}
		io.WriteString(w, replyFrame)
	}
	a, b := localClient(t, handler), localClient(t, handler)
	b.model = "second"
	cat := singleModel(promptClient{a, t, want})
	next := promptClient{b, t, want}
	p := singleModel(next).defaultModel
	cat.profiles = append(cat.profiles, p)
	cat.clients[p.ID] = next
	f := setup(t, nil, Options{Resolver: cat})
	ctx, id := t.Context(), f.session.ID
	f.wait(t, f.start(t, "列出文件并创建初稿"), "completed")
	f.wait(t, f.start(t, "继续"), "completed")
	_, req, err := f.CreateHandoffRequest(ctx, CreateHandoffRequestInput{SessionID: id, Operator: "lisi"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.ResolveHandoffRequest(ctx, ResolveHandoffRequestInput{SessionID: id, RequestID: req.ID, Operator: "zhangsan", Action: "approve"}); err != nil {
		t.Fatal(err)
	}
	run := func(prompt string) {
		r, _, err := f.StartRun(ctx, StartRunInput{SessionID: id, Operator: "lisi", Prompt: prompt})
		if err != nil {
			t.Fatal(err)
		}
		f.wait(t, r, "completed")
	}
	run("我来接手")
	if _, err = f.UpdateSessionModel(ctx, id, "lisi", p.ID); err != nil {
		t.Fatal(err)
	}
	run("换模型继续")
	if calls.Load() != 6 {
		t.Fatal("请求次数异常", calls.Load())
	}
}

func TestFileToolContracts(t *testing.T) {
	type args = map[string]any
	cases := map[string]struct {
		required, optional args
		keywords           []string
	}{
		"list_drafts":  {args{}, nil, []string{"待审草稿", "stale", "截断"}},
		"edit_file":    {args{"path": "README.md", "expectedVersion": 1, "edits": []args{{"oldText": "第二行", "newText": "修改"}}}, args{"summary": "更新"}, []string{"唯一", "局部替换", "256 KiB"}},
		"list_files":   {args{}, args{"dir": "docs"}, []string{"隐藏已标删", "200 项", "共用额度", "截断", "未列出不代表不存在"}},
		"read_file":    {args{"path": "README.md"}, args{"startLine": 1, "maxLines": 2}, []string{"version: vN", "16 KiB", "显式截断标记", "错误消息返回文件版本", "已标删文件不可读"}},
		"search_files": {args{"query": "共享"}, args{"maxResults": 30}, []string{"区分大小写", "字面文本", "200 文件", "2 MiB", "前 200 字符", "未命中不能证明不存在"}},
		"write_file":   {args{"path": "new.md", "content": "", "expectedVersion": 0}, args{"summary": "新建"}, []string{"整文件替换", "不改主目录", "抵消", "禁止覆写二进制文件或目录"}},
		"delete_file":  {args{"path": "README.md", "expectedVersion": 1}, args{"summary": "删除"}, []string{"标记删除", "不改主目录", "删除已有新增草稿前须先完整读取", "抵消", "不可删除目录"}},
	}
	specs := fileTools()
	if len(specs) != len(cases) {
		t.Fatal("工具数量异常", len(specs))
	}
	for _, spec := range specs {
		tc, ok := cases[spec.Name]
		if !ok {
			t.Fatal("未知或重复工具", spec.Name)
		}
		delete(cases, spec.Name)
		t.Run(spec.Name, func(t *testing.T) {
			type schemaNode struct {
				Description                   string
				Minimum, Maximum              json.RawMessage
				MinItems, MaxItems, MinLength int
				Items                         *schemaNode
				Type                          string
				AdditionalProperties          *bool
				Required                      []string
				Properties                    map[string]schemaNode
			}
			var schema schemaNode
			if err := json.Unmarshal(spec.Parameters, &schema); err != nil {
				t.Fatal(err)
			}
			if schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties || schema.Properties == nil {
				t.Fatal("对象约束不完整", string(spec.Parameters))
			}
			for _, key := range tc.keywords {
				if !strings.Contains(spec.Description, key) {
					t.Errorf("工具说明缺少 %q", key)
				}
			}
			full := maps.Clone(tc.required)
			maps.Copy(full, tc.optional)
			if len(schema.Properties) != len(full) || !slices.Equal(slices.Sorted(slices.Values(schema.Required)), slices.Sorted(maps.Keys(tc.required))) {
				t.Fatal("属性或必填项不符", string(spec.Parameters))
			}
			for key, value := range full {
				prop, ok := schema.Properties[key]
				if !ok || strings.TrimSpace(prop.Description) == "" {
					t.Fatalf("%s 缺少定义或说明", key)
				}
				typ, minVal, maxVal := "string", "", ""
				if _, ok := value.(int); ok {
					typ, minVal = "integer", "1"
				}
				if key == "edits" {
					typ = "array"
					item := prop.Items
					if prop.MinItems != 1 || prop.MaxItems != 20 || item == nil || item.Type != "object" || item.AdditionalProperties == nil || *item.AdditionalProperties || len(item.Properties) != 2 || !slices.Equal(item.Required, []string{"oldText", "newText"}) || item.Properties["oldText"].MinLength != 1 || item.Properties["newText"].MinLength != 0 {
						t.Fatal("嵌套编辑契约异常", prop)
					}
					for _, name := range item.Required {
						if v := item.Properties[name]; v.Type != "string" || v.Description == "" {
							t.Fatal(name, v)
						}
					}
				}
				if key == "expectedVersion" {
					minVal = "0"
				}
				if key == "maxResults" {
					maxVal = "30"
				}
				if prop.Type != typ || string(prop.Minimum) != minVal || string(prop.Maximum) != maxVal {
					t.Errorf("%s 类型或上下界不符: %+v", key, prop)
				}
				var words []string
				switch key {
				case "path":
					words = []string{"相对文件路径", "使用 / 分隔", "不含宿主机前缀"}
				case "maxLines":
					words = []string{"16 KiB", "超长单行"}
				case "query":
					words = []string{"不支持正则", "跨行"}
				case "content":
					words = []string{"UTF-8", "256 KiB", "NUL", "空字符串会清空", "剥离", "展示行号"}
				case "summary":
					if spec.Name != "delete_file" {
						words = []string{"变更说明"}
					} else {
						words = []string{"删除原因"}
					}
				case "expectedVersion":
					if spec.Name == "edit_file" {
						words = []string{"新增草稿续改仍传 0"}
					} else if spec.Name == "write_file" {
						words = []string{"新增草稿续改仍传 0", "已标删文本重写传原基线"}
					} else {
						words = []string{"删除新增草稿传 0", "读取错误消息返回的文件版本号"}
					}
				}
				for _, word := range words {
					if !strings.Contains(prop.Description, word) {
						t.Errorf("%s 说明缺少 %q", key, word)
					}
				}
			}

			f := setup(t, NewMockClient(), Options{})
			if err := os.Mkdir(filepath.Join(f.dir, "docs"), 0700); err != nil {
				t.Fatal(err)
			}
			run := f.draftRun(t)
			check := func(input args, want error) {
				t.Helper()
				raw, err := json.Marshal(input)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.executeTool(t.Context(), run.SessionID, run.ID, run.TriggeredBy, ToolCall{Name: spec.Name, Arguments: string(raw)})
				if !errors.Is(err, want) {
					t.Errorf("%s 返回 %v，期望 %v", raw, err, want)
				}
			}
			unknown := maps.Clone(full)
			unknown["unknown"] = true
			check(unknown, errArgs)
			for key := range tc.required {
				missing := maps.Clone(full)
				delete(missing, key)
				want := errArgs
				if key == "path" {
					want = errPath
				}
				check(missing, want)
			}
			for key := range tc.optional {
				invalid := maps.Clone(full)
				invalid[key] = nil
				check(invalid, errArgs)
			}
			check(tc.required, nil)
			// 两次合法修改需要独立的文件状态。
			if spec.Name == "delete_file" || spec.Name == "edit_file" {
				f = setup(t, NewMockClient(), Options{})
				run = f.draftRun(t)
			}
			check(full, nil)
		})
	}
}

func TestPromptToolBoundaries(t *testing.T) {
	ctx := t.Context()
	f := setup(t, NewMockClient(), Options{})
	run := f.draftRun(t)
	call := func(name, args string) (string, error) {
		return f.executeTool(ctx, run.SessionID, run.ID, run.TriggeredBy, ToolCall{Name: name, Arguments: args})
	}
	must := func(name, args string) string {
		t.Helper()
		got, err := call(name, args)
		if err != nil {
			t.Fatalf("%s %s: %v", name, args, err)
		}
		return got
	}
	canceled := func(got, path string) {
		t.Helper()
		snap, err := f.ListChangesets(ctx, run.SessionID)
		if got != "净变更已抵消，已移除草稿 "+path || err != nil || snap.Pending != nil {
			t.Fatal(got, snap.Pending, err)
		}
	}

	// 验证 16 KiB 包含行内截断标记且保持 UTF-8 完整。
	const header = "version: v1\n"
	const prefix = header + "1: "
	line := strings.Repeat("a", (16<<10)-len(prefix)-2)
	if err := os.WriteFile(filepath.Join(f.dir, "long.txt"), []byte(line+"界尾段"), 0600); err != nil {
		t.Fatal(err)
	}
	got := must("read_file", `{"path":"long.txt"}`)
	if !utf8.ValidString(got) || len(got) > 16<<10 || !strings.Contains(got, "单行超过 16 KiB") || !strings.HasPrefix(got, header+"range: lines 1-1") {
		t.Fatalf("超长单行截断错误，返回 %d 字节", len(got))
	}
	if got := must("read_file", `{"path":"long.txt","startLine":2}`); !strings.Contains(got, "越界") {
		t.Fatalf("第二行应提示越界，得到 %q", got)
	}

	must("write_file", `{"path":"new.md","content":"初稿","expectedVersion":0}`)
	if got := must("list_files", "{}"); !strings.Contains(got, "new.md [草稿: 新增]") {
		t.Fatal(got)
	}
	const readNew = `{"path":"new.md"}`
	if got := must("read_file", readNew); got != "version: v0 (draft)\nrange: lines 1-1 / total 1 (6 bytes, trailing_newline=false)\n1: 初稿\n" {
		t.Fatal(got)
	}
	must("write_file", `{"path":"new.md","content":"初稿续写","expectedVersion":0}`)
	if got := must("read_file", readNew); got != "version: v0 (draft)\nrange: lines 1-1 / total 1 (12 bytes, trailing_newline=false)\n1: 初稿续写\n" {
		t.Fatal(got)
	}
	canceled(must("delete_file", `{"path":"new.md","expectedVersion":0}`), "new.md")

	const readText = `{"path":"README.md"}`
	const rewrite = `{"path":"README.md","content":"共享资料甲\n第二行补充","expectedVersion":1}`
	if got := must("read_file", readText); got != header+"range: lines 1-2 / total 2 (25 bytes, trailing_newline=false)\n1: 共享资料甲\n2: 第二行\n" {
		t.Fatal(got)
	}
	must("delete_file", `{"path":"README.md","expectedVersion":1}`)
	if body, err := call("read_file", readText); !errors.Is(err, storage.ErrDraftAlreadyDeleted) || body != "" || strings.ContainsAny(err.Error(), "0123456789") {
		t.Fatal(body, err)
	}
	must("write_file", rewrite)
	if got := must("read_file", readText); got != "version: v1 (draft)\nrange: lines 1-2 / total 2 (31 bytes, trailing_newline=false)\n1: 共享资料甲\n2: 第二行补充\n" {
		t.Fatal(got)
	}
	canceled(must("write_file", `{"path":"README.md","content":"共享资料甲\n第二行","expectedVersion":1}`), "README.md")

	must("write_file", rewrite)
	if _, err := f.files.(*filesvc.Service).Delete(ctx, "README.md", 1, "zhangsan"); err != nil {
		t.Fatal(err)
	}
	if got := must("read_file", readText); !strings.HasPrefix(got, "version: v1 (draft; stale, main is v0)\n主目录已更新，请先由成员撤销该条草稿后再重读主目录\n") {
		t.Fatal(got)
	}

	if err := os.WriteFile(filepath.Join(f.dir, "data.bin"), []byte("a\x00b"), 0600); err != nil {
		t.Fatal(err)
	}
	body, err := call("read_file", `{"path":"data.bin"}`)
	if err == nil || body != "" {
		t.Fatal("二进制读取应返回工具错误", body, err)
	}
	_, number, ok := strings.Cut(err.Error(), "文件版本 v")
	version, parseErr := strconv.Atoi(number)
	if !ok || parseErr != nil || version != 1 {
		t.Fatal("缺少正确的二进制版本", err)
	}
	args := fmt.Sprintf(`{"path":"data.bin","expectedVersion":%d}`, version)
	if got := must("delete_file", args); got != "已在草稿中标记删除 data.bin" {
		t.Fatal(got)
	}
	if _, err := call("write_file", `{"path":"data.bin","content":"文本","expectedVersion":1}`); !errors.Is(err, filesvc.ErrBinaryFile) {
		t.Fatal("二进制墓碑应拒绝文本覆写", err)
	}
}
