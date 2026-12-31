//go:build e2e

// Package e2e runs the owui binary against a real Open WebUI server that is
// connected to a mock model provider. See .github/workflows/compat.yml.
package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/toonvank/owui/internal/api"
	"github.com/toonvank/owui/internal/config"
)

const (
	mockModel = "mock-model"
	mockReply = "mock reply"
)

// provider is a minimal OpenAI-compatible server that records chat requests.
type provider struct {
	mu    sync.Mutex
	chats []providerChat
}

type providerChat struct {
	stream bool
	body   string
}

func startProvider(t *testing.T, addr string) *provider {
	t.Helper()
	p := &provider{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"object": "list", "data": []any{
			map[string]any{"id": mockModel, "object": "model", "owned_by": "mock"},
		}})
	})
	mux.HandleFunc("/v1/embeddings", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input any `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		n := 1
		if list, ok := req.Input.([]any); ok {
			n = len(list)
		}
		data := make([]any, n)
		for i := range data {
			// Identical vectors make every chunk a perfect match.
			data[i] = map[string]any{"object": "embedding", "index": i, "embedding": []float64{1, 0, 0, 0, 0, 0, 0, 0}}
		}
		writeJSON(w, map[string]any{"object": "list", "model": "mock-embedding", "data": data})
	})
	mux.HandleFunc("/v1/chat/completions", p.chat)

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return p
}

func (p *provider) chat(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var req struct {
		Stream bool `json:"stream"`
	}
	_ = json.Unmarshal(raw, &req)
	p.mu.Lock()
	p.chats = append(p.chats, providerChat{stream: req.Stream, body: string(raw)})
	p.mu.Unlock()

	if !req.Stream {
		writeJSON(w, map[string]any{"id": "1", "object": "chat.completion", "model": mockModel, "choices": []any{
			map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": mockReply}},
		}})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	chunk := func(delta map[string]any, finish any) {
		b, _ := json.Marshal(map[string]any{"id": "1", "object": "chat.completion.chunk", "model": mockModel, "choices": []any{
			map[string]any{"index": 0, "delta": delta, "finish_reason": finish},
		}})
		_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
		w.(http.Flusher).Flush()
	}
	for _, word := range strings.SplitAfter(mockReply, " ") {
		chunk(map[string]any{"role": "assistant", "content": word}, nil)
	}
	chunk(map[string]any{}, "stop")
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
}

// containing returns the recorded chat requests whose body includes s.
func (p *provider) containing(s string) []providerChat {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []providerChat
	for _, c := range p.chats {
		if strings.Contains(c.body, s) {
			out = append(out, c)
		}
	}
	return out
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func env(t *testing.T, key string) string {
	t.Helper()
	v := os.Getenv(key)
	if v == "" {
		t.Fatalf("%s is not set", key)
	}
	return v
}

func TestOpenWebUI(t *testing.T) {
	serverURL := env(t, "OWUI_E2E_URL")
	email := env(t, "OWUI_E2E_EMAIL")
	password := env(t, "OWUI_E2E_PASSWORD")
	mock := startProvider(t, env(t, "OWUI_E2E_PROVIDER_ADDR"))

	home := t.TempDir()
	bin := filepath.Join(t.TempDir(), "owui")
	if out, err := exec.Command("go", "build", "-o", bin, "../cmd/owui").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}

	owuiInput := func(t *testing.T, input string, args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "OWUI_MODEL=" + mockModel, "NO_COLOR=1"}
		cmd.Stdin = strings.NewReader(input)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil || strings.Contains(stderr.String(), "✗") {
			t.Fatalf("owui %s: %v\nstdout: %s\nstderr: %s", strings.Join(args, " "), err, &stdout, &stderr)
		}
		return stdout.String()
	}
	owui := func(t *testing.T, args ...string) string {
		t.Helper()
		return owuiInput(t, "", args...)
	}
	owuiJSON := func(t *testing.T, out any, args ...string) {
		t.Helper()
		s := owui(t, append(args, "--json")...)
		if err := json.Unmarshal([]byte(s), out); err != nil {
			t.Fatalf("owui %s: invalid JSON: %v\n%s", strings.Join(args, " "), err, s)
		}
	}
	// step stops the run on failure, because later steps build on earlier ones.
	step := func(name string, f func(t *testing.T)) {
		if !t.Run(name, f) {
			t.FailNow()
		}
	}

	step("login with password", func(t *testing.T) {
		owui(t, "auth", "login", "--url", serverURL, "--email", email, "--password", password)
		owui(t, "chats", "list")
	})

	var key string
	step("API key", func(t *testing.T) {
		auth, err := api.New(config.Config{BaseURL: serverURL}).SignIn(email, password)
		if err != nil {
			t.Fatal(err)
		}
		var res struct {
			APIKey string `json:"api_key"`
		}
		post(t, serverURL+"/api/v1/auths/api_key", auth.Token, nil, &res)
		key = res.APIKey
		owui(t, "auth", "token", key) // later steps authenticate with the key
	})
	client := api.New(config.Config{BaseURL: serverURL, APIKey: key, TimeoutSec: 60})

	step("doctor", func(t *testing.T) {
		if out := owui(t, "doctor"); !strings.Contains(out, "models available") {
			t.Fatalf("unexpected output:\n%s", out)
		}
	})

	step("models and functions", func(t *testing.T) {
		if out := owui(t, "models", "list"); !strings.Contains(out, mockModel) {
			t.Fatalf("%s missing from:\n%s", mockModel, out)
		}
		owui(t, "functions", "list")
	})

	step("chat without streaming", func(t *testing.T) {
		if out := owui(t, "chat", "--no-stream", "prompt-sync"); strings.TrimSpace(out) != mockReply {
			t.Fatalf("reply = %q", out)
		}
	})

	step("chat with streaming", func(t *testing.T) {
		if out := owui(t, "chat", "--stream", "prompt-stream"); strings.TrimSpace(out) != mockReply {
			t.Fatalf("reply = %q", out)
		}
		// The client silently retries without streaming, which would hide a break.
		for _, c := range mock.containing("prompt-stream") {
			if !c.stream {
				t.Fatal("streaming failed and fell back to a plain request")
			}
		}
	})

	// Without a terminal, plain `owui` reads prompts from stdin through the same
	// session code as the TUI.
	step("interactive session", func(t *testing.T) {
		out := owuiInput(t, "prompt-first\nprompt-second\n")
		if strings.Count(out, mockReply) != 2 {
			t.Fatalf("expected two replies:\n%s", out)
		}
		second := mock.containing("prompt-second")
		if len(second) != 1 || !strings.Contains(second[0].body, "prompt-first") {
			t.Fatalf("second prompt was sent without its history: %+v", second)
		}
	})

	upload := func(t *testing.T, name, content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		var file struct {
			ID string `json:"id"`
		}
		owuiJSON(t, &file, "files", "upload", path)
		if file.ID == "" {
			t.Fatal("upload returned no ID")
		}
		return file.ID
	}

	step("file context reaches the model", func(t *testing.T) {
		id := upload(t, "file.txt", "The file codeword is zanzibar-4417.")
		owui(t, "chat", "--no-stream", "--file", id, "What is the file codeword?")
		if len(mock.containing("zanzibar-4417")) == 0 {
			t.Fatal("the model never received the file content")
		}
		owui(t, "files", "delete", id)
	})

	step("knowledge context reaches the model", func(t *testing.T) {
		var kb struct {
			ID string `json:"id"`
		}
		owuiJSON(t, &kb, "knowledge", "create", "e2e", "--description", "e2e test")
		id := upload(t, "kb.txt", "The collection codeword is marrakesh-9021.")
		owui(t, "knowledge", "add-file", kb.ID, id)
		if out := owui(t, "knowledge", "list"); !strings.Contains(out, "e2e") {
			t.Fatalf("collection missing from:\n%s", out)
		}
		owui(t, "chat", "--no-stream", "--collection", kb.ID, "What is the collection codeword?")
		if len(mock.containing("marrakesh-9021")) == 0 {
			t.Fatal("the model never received the collection content")
		}
		owui(t, "knowledge", "delete", kb.ID)
	})

	step("server chats", func(t *testing.T) {
		var chat struct {
			ID string `json:"id"`
		}
		post(t, serverURL+"/api/v1/chats/new", key, map[string]any{"chat": map[string]any{
			"title":  "e2e chat",
			"models": []string{mockModel},
			"history": map[string]any{"currentId": "m2", "messages": map[string]any{
				"m1": map[string]any{"id": "m1", "parentId": nil, "childrenIds": []string{"m2"}, "role": "user", "content": "earlier question"},
				"m2": map[string]any{"id": "m2", "parentId": "m1", "childrenIds": []string{}, "role": "assistant", "content": "earlier answer"},
			}},
		}}, &chat)

		if err := client.UpdateChatTitle(chat.ID, "renamed chat"); err != nil {
			t.Fatal(err)
		}
		if out := owui(t, "chats", "list"); !strings.Contains(out, "renamed chat") {
			t.Fatalf("renamed chat missing from:\n%s", out)
		}

		var loaded api.LoadedChat
		owuiJSON(t, &loaded, "chats", "load", chat.ID[:8])
		if len(loaded.Messages) != 2 || loaded.Messages[1].Content != "earlier answer" {
			t.Fatalf("messages after rename = %+v", loaded.Messages)
		}

		var pin struct {
			Pinned bool `json:"pinned"`
		}
		owuiJSON(t, &pin, "chats", "pin", chat.ID)
		pinned, err := client.ListPinnedChats()
		if err != nil {
			t.Fatal(err)
		}
		if !pin.Pinned || len(pinned) != 1 || pinned[0].ID != chat.ID {
			t.Fatalf("pin = %v, pinned chats = %+v", pin.Pinned, pinned)
		}

		owui(t, "chat", "--no-stream", "--resume", chat.ID[:8], "prompt-resume")
		resumed := mock.containing("prompt-resume")
		if len(resumed) == 0 || !strings.Contains(resumed[0].body, "earlier answer") {
			t.Fatalf("resumed chat was sent without its history: %+v", resumed)
		}
		var after api.LoadedChat
		owuiJSON(t, &after, "chats", "load", chat.ID)
		if !reflect.DeepEqual(after.Messages, loaded.Messages) {
			t.Fatalf("resuming changed the saved chat: %+v", after.Messages)
		}

		owui(t, "chats", "delete", chat.ID)
		if out := owui(t, "chats", "list"); strings.Contains(out, "renamed chat") {
			t.Fatal("deleted chat is still listed")
		}
	})
}

// post calls endpoints the CLI has no command for.
func post(t *testing.T, url, token string, body, out any) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST %s: %s: %s", url, resp.Status, data)
	}
	if err := json.Unmarshal(data, out); err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
}
