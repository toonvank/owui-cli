package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/toonvank/owui/internal/config"
)

func TestChatSendsTypedFiles(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat/completions" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer srv.Close()

	client := New(config.Config{BaseURL: srv.URL})
	_, err := client.ChatWithOptions([]Message{{Role: "user", Content: "hi"}}, "m1", false, &ChatOptions{
		FileIDs:           []string{"f1", "f2"},
		Collection:        "kb1",
		SkipModelFeatures: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	want := []any{
		map[string]any{"type": "file", "id": "f1"},
		map[string]any{"type": "file", "id": "f2"},
		map[string]any{"type": "collection", "id": "kb1"},
	}
	if !reflect.DeepEqual(got["files"], want) {
		t.Fatalf("files = %v, want %v", got["files"], want)
	}
	if _, ok := got["collection"]; ok {
		t.Fatal("request must not send the unsupported top-level collection field")
	}
}

func TestListModelsEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()

	models, err := New(config.Config{BaseURL: srv.URL}).ListModels()
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 0 {
		t.Fatalf("models = %v, want none", models)
	}
}

func TestUploadFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":true,"id":"f1","user_id":"u1","filename":"notes.txt","data":{"status":"pending"}}`))
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := New(config.Config{BaseURL: srv.URL}).UploadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "f1" || got.Name != "notes.txt" {
		t.Fatalf("upload = %+v", got)
	}
}

func TestSignInWithoutTokenFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"next_step":"mfa"}`))
	}))
	defer srv.Close()

	client := New(config.Config{BaseURL: srv.URL})
	if _, err := client.SignIn("a@example.com", "pw"); err == nil {
		t.Fatal("expected an error when the server returns no token")
	}
}
