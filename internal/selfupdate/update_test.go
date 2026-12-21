package selfupdate

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func response(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
}

func TestLatest(t *testing.T) {
	for _, tt := range []struct {
		name, tag, current, extra string
		wantUpdate, wantErr       bool
	}{
		{"newer", "v1.10.0", "v1.9.0", "", true, false},
		{"same", "v1.0.0", "v1.0.0", "", false, false},
		{"older", "v1.0.0", "v1.1.0", "", false, false},
		{"stable after beta", "v1.0.0", "v1.0.0-beta.19", "", true, false},
		{"beta", "v1.1.0-beta.1", "v1.0.0", "", false, true},
		{"draft", "v1.1.0", "v1.0.0", `"draft":true,`, false, true},
		{"prerelease", "v1.1.0", "v1.0.0", `"prerelease":true,`, false, true},
		{"moving tag", "plugin", "v1.0.0", "", false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != latestURL {
					t.Fatal("unexpected metadata endpoint")
				}
				return response(fmt.Sprintf(`{%s"tag_name":%q,"assets":[{"name":"version.json"},{"name":%q,"size":3,"digest":"sha256:%x"}]}`, tt.extra, tt.tag, assetName(), sha256.Sum256([]byte("bot")))), nil
			})}
			tag, a, err := latest(t.Context(), c, tt.current)
			if (err != nil) != tt.wantErr || (tag != "") != tt.wantUpdate || tt.wantUpdate && (tag != tt.tag || a.Name != assetName()) {
				t.Fatalf("latest = %q, %+v, %v", tag, a, err)
			}
		})
	}
}

func TestCheckRejectsInvalidRelease(t *testing.T) {
	for _, assets := range []string{`[]`, fmt.Sprintf(`[{"name":%q,"size":3}]`, assetName()), fmt.Sprintf(`[{"name":%q,"digest":"sha256:%x"}]`, assetName(), sha256.Sum256(nil))} {
		c := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != latestURL {
				t.Fatal("unexpected download")
			}
			return response(`{"tag_name":"v2.0.0","assets":` + assets + `}`), nil
		})}
		if _, err := Check(t.Context(), c, "v1.0.0"); err == nil {
			t.Fatal("accepted invalid release")
		}
	}
}

func TestCheckRejectsExternalRedirect(t *testing.T) {
	c := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != latestURL {
			t.Fatal("followed external redirect")
		}
		resp := response("")
		resp.StatusCode = http.StatusFound
		resp.Header = http.Header{"Location": {"https://example.org/download?signature=private"}}
		return resp, nil
	})}
	if _, err := Check(t.Context(), c, "v1.0.0"); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("redirect error = %v", err)
	}
}

func TestWriteBinary(t *testing.T) {
	const content = "release"
	a := asset{Size: int64(len(content)), Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(content)))}
	for _, body := range []string{content, "releas", "release!", "replace"} {
		f, err := os.CreateTemp(t.TempDir(), "binary")
		if err != nil {
			t.Fatal(err)
		}
		err = writeBinary(f, strings.NewReader(body), a, 0o750)
		if closeErr := f.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if (err == nil) != (body == content) {
			t.Fatalf("writeBinary(%q) = %v", body, err)
		}
		if err == nil {
			assertContent(t, f.Name(), content)
		}
	}
}

func TestStageRejectsBadDownloads(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "bot")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := asset{Name: assetName(), Size: 3, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("new")))}
	for _, body := range []string{"bad", "new"} {
		c := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != "https://github.com/"+repository+"/releases/download/v1.0.1/"+a.Name {
				t.Fatal("unexpected download endpoint")
			}
			return response(body), nil
		})}
		info, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stage(t.Context(), c, target, "v1.0.1", a, info); err == nil {
			t.Fatal("accepted invalid binary")
		}
		if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
			t.Fatalf("staging files: %v, %v", files, err)
		}
		assertContent(t, target, "old")
	}
}

func assertContent(t *testing.T, path, want string) {
	t.Helper()
	if data, err := os.ReadFile(path); err != nil || string(data) != want {
		t.Fatalf("%s = %q, %v", path, data, err)
	}
}

func TestReplaceAndRestart(t *testing.T) {
	for _, mode := range []string{"success", "restart failure", "target changed", "backup occupied"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			target, staged := filepath.Join(dir, "bot"), filepath.Join(dir, "new")
			write := func(name, data string) {
				t.Helper()
				if err := os.WriteFile(name, []byte(data), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write(target, "original")
			write(staged, "updated")
			original, err := os.Stat(target)
			if err != nil {
				t.Fatal(err)
			}
			u := Update{target: target, staged: staged, original: original}
			want := "original"
			switch mode {
			case "target changed":
				if err := os.Rename(target, target+".moved"); err != nil {
					t.Fatal(err)
				}
				write(target, "manual")
				want = "manual"
			case "backup occupied":
				write(target+".previous", "unrelated")
			case "success":
				want = "updated"
			}
			started := false
			err = u.apply(func(path string) error {
				started = true
				assertContent(t, path, "updated")
				assertContent(t, target+".previous", "original")
				if mode == "restart failure" {
					return errors.New("start failed")
				}
				return nil
			})
			if (err == nil) != (mode == "success") || started != (mode == "success" || mode == "restart failure") {
				t.Fatalf("started=%t error=%v", started, err)
			}
			assertContent(t, target, want)
			if mode == "backup occupied" {
				assertContent(t, target+".previous", "unrelated")
			}
			if _, err := os.Stat(staged); !os.IsNotExist(err) {
				t.Fatalf("staged: %v", err)
			}
		})
	}
}

func TestReplaceRotatesBackup(t *testing.T) {
	dir := t.TempDir()
	target, staged := filepath.Join(dir, "bot"), filepath.Join(dir, "new")
	backup := target + ".previous"
	for _, version := range []string{"one", "two", "three"} {
		if err := os.WriteFile(staged, []byte(version), 0o755); err != nil {
			t.Fatal(err)
		}
		if version == "one" {
			if err := os.Rename(staged, target); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := replace(target, staged, backup); err != nil {
			t.Fatal(err)
		}
		assertContent(t, target, version)
	}
	assertContent(t, backup, "two")
	if err := replace(target+".missing", staged, backup); err == nil {
		t.Fatal("expected backup failure")
	}
	assertContent(t, backup, "two")
}
