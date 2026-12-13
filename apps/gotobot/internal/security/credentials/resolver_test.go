package credentials

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

type referenceStore map[string]string

func (s referenceStore) CredentialReference(id string) (string, bool) {
	value, ok := s[id]
	return value, ok
}

func TestResolverEnvFileCookieAndMaterialize(t *testing.T) {
	root := t.TempDir()
	cookie := filepath.Join(root, "acct.cookie.json")
	file := filepath.Join(root, "secret.yaml")
	if err := os.WriteFile(cookie, []byte(`{"cookie":"value"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("key: value"), 0o600); err != nil {
		t.Fatal(err)
	}
	resolver, err := New(Config{CredentialDir: root, AllowedRoots: []string{root}, TempDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TGBOT_TEST_SECRET", "environment-secret")
	for ref, want := range map[string]string{
		"env:TGBOT_TEST_SECRET": "environment-secret",
		"file:" + file:          "key: value",
		"cookie:acct":           `{"cookie":"value"}`,
	} {
		got, err := resolver.Resolve(context.Background(), ref)
		if err != nil || string(got) != want {
			t.Fatalf("Resolve(%q)=%q err=%v", ref, got, err)
		}
	}
	path, cleanup, err := resolver.Materialize(context.Background(), "env:TGBOT_TEST_SECRET", ".yaml")
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "environment-secret" {
		t.Fatalf("materialized=%q err=%v", data, err)
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("temp credential still exists: %v", err)
	}
}

func TestResolverRejectsSymlinkAndOutsideRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires privileges on some Windows hosts")
	}
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	resolver, err := New(Config{AllowedRoots: []string{root}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.Resolve(context.Background(), "file:"+outside); err == nil {
		t.Fatal("outside root accepted")
	}
	if _, err := resolver.Resolve(context.Background(), "file:"+link); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestAccountMaterializerUsesReferenceThenLegacyFallback(t *testing.T) {
	root := t.TempDir()
	legacy := filepath.Join(root, "legacy.json")
	referenced := filepath.Join(root, "referenced.json")
	for path, value := range map[string]string{legacy: "legacy", referenced: "referenced"} {
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	resolver, err := New(Config{AllowedRoots: []string{root}})
	if err != nil {
		t.Fatal(err)
	}
	materializer := AccountMaterializer{Store: referenceStore{"preferred": "file:" + referenced}, Resolver: resolver}
	path, cleanup, err := materializer.ResolveCredential(context.Background(), "preferred", root, ".json")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if path != referenced {
		t.Fatalf("referenced path=%q", path)
	}
	path, cleanup, err = materializer.ResolveCredential(context.Background(), "legacy", root, ".json")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if path != legacy {
		t.Fatalf("legacy path=%q", path)
	}
}

func TestJSONPointerSelection(t *testing.T) {
	doc := map[string]any{"service": map[string]any{"tokens": []any{"first", "value"}}}
	value, err := jsonPointer(doc, "/service/tokens/1")
	if err != nil || value != "value" {
		t.Fatalf("value=%#v err=%v", value, err)
	}
}

func TestAccountMaterializerDoesNotPassCookieJSONAsBiliupYAML(t *testing.T) {
	root := t.TempDir()
	legacy := filepath.Join(root, "bili-main.yaml")
	cookie := filepath.Join(root, "bili-main.cookie.json")
	if err := os.WriteFile(legacy, []byte("users: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cookie, []byte(`{"SESSDATA":"cookie"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	resolver, err := New(Config{CredentialDir: root, AllowedRoots: []string{root}})
	if err != nil {
		t.Fatal(err)
	}
	materializer := AccountMaterializer{Store: referenceStore{"bili-main": "cookie:bili-main"}, Resolver: resolver}
	path, cleanup, err := materializer.ResolveCredential(context.Background(), "bili-main", root, ".yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if path != legacy {
		t.Fatalf("biliup yaml path=%q want legacy %q", path, legacy)
	}
	path, cleanup, err = materializer.ResolveCredential(context.Background(), "bili-main", root, ".json")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if path != cookie {
		t.Fatalf("cookie json path=%q want %q", path, cookie)
	}
}
