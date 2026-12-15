package builtin

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"kama/internal/tools"
)

type fakeNoteSink struct {
	contents []string
	err      error
}

func (f *fakeNoteSink) AppendNote(content string) error {
	if f.err != nil {
		return f.err
	}
	f.contents = append(f.contents, content)
	return nil
}

type createCall struct {
	subject, description string
	blockedBy            []string
}

type updateCall struct {
	taskID, status string
	add, remove    []string
}

type fakeTaskStore struct {
	creates   []createCall
	gets      []string
	updates   []updateCall
	listCalls int

	createJSON json.RawMessage
	getJSON    json.RawMessage
	updateJSON json.RawMessage
	listText   string
	err        error
}

func (f *fakeTaskStore) Create(subject, description string, blockedBy []string) (json.RawMessage, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.creates = append(f.creates, createCall{subject, description, blockedBy})
	return f.createJSON, nil
}

func (f *fakeTaskStore) Get(taskID string) (json.RawMessage, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.gets = append(f.gets, taskID)
	return f.getJSON, nil
}

func (f *fakeTaskStore) List() (string, error) {
	if f.err != nil {
		return "", f.err
	}
	f.listCalls++
	return f.listText, nil
}

func (f *fakeTaskStore) Update(taskID string, status string, add, remove []string) (json.RawMessage, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.updates = append(f.updates, updateCall{taskID, status, add, remove})
	return f.updateJSON, nil
}

func TestNoteSaveTool(t *testing.T) {
	sink := &fakeNoteSink{}
	tool := NewNoteSaveTool(sink)

	t.Run("saves stripped content", func(t *testing.T) {
		res, err := tool.Invoke(testCtx, decodeForTest(t, tool, `{"content":"  remember this  "}`))
		if err != nil || res.IsError || res.Content != "saved" {
			t.Fatalf("unexpected result: res=%+v err=%v", res, err)
		}
		if !reflect.DeepEqual(sink.contents, []string{"remember this"}) {
			t.Fatalf("sink got %v", sink.contents)
		}
	})

	t.Run("rejects blank content", func(t *testing.T) {
		before := len(sink.contents)
		res, err := tool.Invoke(testCtx, decodeForTest(t, tool, `{"content":"   "}`))
		if err != nil || !res.IsError || res.ErrorType != errorTypeRuntime || res.Content != "empty content" {
			t.Fatalf("unexpected result: res=%+v err=%v", res, err)
		}
		if len(sink.contents) != before {
			t.Fatal("blank content must not reach the sink")
		}
	})

	t.Run("sink error becomes runtime error", func(t *testing.T) {
		broken := &fakeNoteSink{err: errors.New("disk full")}
		res, err := NewNoteSaveTool(broken).Invoke(testCtx, decodeForTest(t, tool, `{"content":"x"}`))
		if err != nil || !res.IsError || res.ErrorType != errorTypeRuntime || !strings.Contains(res.Content, "disk full") {
			t.Fatalf("unexpected result: res=%+v err=%v", res, err)
		}
	})
}

func TestTaskTools(t *testing.T) {
	wantJSON := json.RawMessage(`{"id":"1","subject":"write tests","status":"pending"}`)
	store := &fakeTaskStore{
		createJSON: wantJSON,
		getJSON:    wantJSON,
		updateJSON: wantJSON,
		listText:   "[ ] #1: write tests",
	}

	createTool := NewTaskCreateTool(store)
	res, err := createTool.Invoke(testCtx, decodeForTest(t, createTool,
		`{"subject":"write tests","description":"cover tools","blocked_by":[2,"3"],"extra":1}`))
	if err != nil || res.IsError || res.Content != string(wantJSON) {
		t.Fatalf("task_create: res=%+v err=%v", res, err)
	}
	wantCreate := []createCall{{"write tests", "cover tools", []string{"2", "3"}}}
	if !reflect.DeepEqual(store.creates, wantCreate) {
		t.Fatalf("task_create args = %+v, want %+v", store.creates, wantCreate)
	}

	getTool := NewTaskGetTool(store)
	res, err = getTool.Invoke(testCtx, decodeForTest(t, getTool, `{"task_id":7}`))
	if err != nil || res.IsError || res.Content != string(wantJSON) {
		t.Fatalf("task_get: res=%+v err=%v", res, err)
	}
	if !reflect.DeepEqual(store.gets, []string{"7"}) {
		t.Fatalf("task_get args = %v", store.gets)
	}

	listTool := NewTaskListTool(store)
	res, err = listTool.Invoke(testCtx, decodeForTest(t, listTool, `{}`))
	if err != nil || res.IsError || res.Content != store.listText || store.listCalls != 1 {
		t.Fatalf("task_list: res=%+v err=%v listCalls=%d", res, err, store.listCalls)
	}

	updateTool := NewTaskUpdateTool(store)
	res, err = updateTool.Invoke(testCtx, decodeForTest(t, updateTool,
		`{"task_id":3,"status":"in_progress","add_blocked_by":[4],"remove_blocked_by":[5]}`))
	if err != nil || res.IsError || res.Content != string(wantJSON) {
		t.Fatalf("task_update: res=%+v err=%v", res, err)
	}
	wantUpdate := []updateCall{{"3", "in_progress", []string{"4"}, []string{"5"}}}
	if !reflect.DeepEqual(store.updates, wantUpdate) {
		t.Fatalf("task_update args = %+v, want %+v", store.updates, wantUpdate)
	}
}

func TestTaskToolErrors(t *testing.T) {
	store := &fakeTaskStore{err: errors.New("no such task")}
	createTool := NewTaskCreateTool(store)
	getTool := NewTaskGetTool(store)
	listTool := NewTaskListTool(store)
	updateTool := NewTaskUpdateTool(store)

	cases := []struct {
		name string
		tool tools.Tool
		raw  string
	}{
		{"create store failure", createTool, `{"subject":"s"}`},
		{"get store failure", getTool, `{"task_id":1}`},
		{"list store failure", listTool, `{}`},
		{"update store failure", updateTool, `{"task_id":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := tc.tool.Invoke(testCtx, decodeForTest(t, tc.tool, tc.raw))
			if err != nil || !res.IsError || res.ErrorType != errorTypeRuntime || !strings.Contains(res.Content, "no such task") {
				t.Fatalf("unexpected result: res=%+v err=%v", res, err)
			}
		})
	}

	t.Run("invalid status is runtime error", func(t *testing.T) {
		goodStore := &fakeTaskStore{updateJSON: json.RawMessage(`{}`)}
		tool := NewTaskUpdateTool(goodStore)
		res, err := tool.Invoke(testCtx, decodeForTest(t, tool, `{"task_id":1,"status":"bogus"}`))
		if err != nil || !res.IsError || res.ErrorType != errorTypeRuntime || !strings.Contains(res.Content, "invalid status") {
			t.Fatalf("unexpected result: res=%+v err=%v", res, err)
		}
		if len(goodStore.updates) != 0 {
			t.Fatal("invalid status must not reach the store")
		}
	})

	t.Run("missing required fields are schema errors", func(t *testing.T) {
		cases := []struct {
			tool tools.Tool
			raw  string
		}{
			{createTool, `{"description":"x"}`},
			{getTool, `{}`},
			{updateTool, `{"status":"pending"}`},
			{NewNoteSaveTool(&fakeNoteSink{}), `{}`},
		}
		for _, tc := range cases {
			if _, err := tc.tool.DecodeParams(json.RawMessage(tc.raw)); err == nil {
				t.Fatalf("%s: expected schema error for %s", tc.tool.Name(), tc.raw)
			}
		}
	})
}

func TestToolMetadata(t *testing.T) {
	store := &fakeTaskStore{}
	cases := []struct {
		tool tools.Tool
		name string
	}{
		{NewBashTool(), "bash"},
		{NewReadFileTool(), "read_file"},
		{NewWriteFileTool(), "write_file"},
		{NewListDirTool(), "list_dir"},
		{NewNoteSaveTool(&fakeNoteSink{}), "note_save"},
		{NewTaskCreateTool(store), "task_create"},
		{NewTaskGetTool(store), "task_get"},
		{NewTaskListTool(store), "task_list"},
		{NewTaskUpdateTool(store), "task_update"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.tool.Name() != tc.name {
				t.Fatalf("Name() = %q, want %q", tc.tool.Name(), tc.name)
			}
			if tc.tool.Description() == "" {
				t.Fatal("empty Description")
			}
			var schema struct {
				Type       string                    `json:"type"`
				Properties map[string]map[string]any `json:"properties"`
				Required   []string                  `json:"required"`
			}
			if err := json.Unmarshal(tc.tool.InputSchema(), &schema); err != nil {
				t.Fatalf("invalid InputSchema JSON: %v", err)
			}
			if schema.Type != "object" || schema.Properties == nil {
				t.Fatalf("InputSchema = %s", tc.tool.InputSchema())
			}
		})
	}
}
