package native

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/imagestore"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func callReadImageWithMeta(t *testing.T, catalog *tools.Catalog, format tools.ResultFormat, workspace, argsJSON string) (json.RawMessage, tools.ToolMeta) {
	t.Helper()
	cat := catalog.WithResultFormat(format)
	raw, meta, err := cat.ExecuteFunctionCallWithMeta(
		context.Background(),
		json.RawMessage(`{"type":"function_call","call_id":"call_1","name":"read_image","arguments":`+quoteJSON(argsJSON)+`}`),
		tools.ExecutionContext{CallID: "call_1", WorkspaceRoot: workspace},
	)
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Type   string          `json:"type"`
		CallID string          `json:"call_id"`
		Output json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil || item.Type != "function_call_output" || item.CallID != "call_1" {
		t.Fatalf("function_call_output = %s (err %v)", raw, err)
	}
	if meta == nil {
		t.Fatal("expected non-nil ToolMeta")
	}
	return item.Output, *meta
}

func decodeErrorString(t *testing.T, output json.RawMessage) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(output, &s); err != nil {
		t.Fatalf("expected JSON string error output, got %s (err %v)", output, err)
	}
	return s
}

func TestReadImageResultV1AndV2(t *testing.T) {
	storeDir := t.TempDir()
	store := imagestore.New(imagestore.Options{Dir: storeDir, MinBytes: 1, MaxFileBytes: 128 << 20, MaxTotalBytes: 256 << 20})

	tool, err := NewReadImageTool(sessionfs.NativeReadImageSettings{MaxImageBytes: 1024}, store)
	if err != nil {
		t.Fatal(err)
	}
	if tool.Execute != nil || tool.ExecuteResult != nil || tool.ExecuteOutput == nil {
		t.Fatalf("read_image must use ExecuteOutput only: Execute=%v ExecuteResult=%v ExecuteOutput=%v",
			tool.Execute != nil, tool.ExecuteResult != nil, tool.ExecuteOutput != nil)
	}
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}

	workspace := t.TempDir()
	var smallPNG bytes.Buffer
	if err := png.Encode(&smallPNG, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "ok.png"), smallPNG.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "text.txt"), []byte("not an image"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "huge.png"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(workspace, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}

	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.png")
	if err := os.WriteFile(outsideFile, smallPNG.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	// Stored image for image_too_large ref test.
	item := []byte(`{"type":"function_call_output","call_id":"c","output":[{"type":"input_image","image_url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(smallPNG.Bytes()) + `"}]}`)
	stored, _ := store.Externalize(item)
	storedNames := imagestore.RefNames(stored)
	if len(storedNames) != 1 {
		t.Fatalf("setup: expected 1 stored ref, got %v", storedNames)
	}
	bigRefName := storedNames[0]
	f, err := os.OpenFile(filepath.Join(storeDir, bigRefName), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(4096); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	t.Run("success_multimodal", func(t *testing.T) {
		out1, meta1 := callReadImageWithMeta(t, catalog, tools.ResultFormatV1, workspace, `{"path":"ok.png"}`)
		if !meta1.OK || meta1.Status != tools.StatusOK {
			t.Fatalf("v1 meta = %+v", meta1)
		}
		mime1, got1 := requireImagePart(t, out1)
		if mime1 != "image/png" || !bytes.Equal(got1, smallPNG.Bytes()) {
			t.Fatalf("v1 image mismatch: mime=%s", mime1)
		}

		out2, meta2 := callReadImageWithMeta(t, catalog, tools.ResultFormatV2, workspace, `{"path":"ok.png"}`)
		if !meta2.OK || meta2.Status != tools.StatusOK {
			t.Fatalf("v2 meta = %+v", meta2)
		}
		if !bytes.Equal(out1, out2) {
			t.Fatalf("v2 multimodal part changed:\nv1=%s\nv2=%s", out1, out2)
		}
	})

	t.Run("unsupported_image", func(t *testing.T) {
		out1, meta1 := callReadImageWithMeta(t, catalog, tools.ResultFormatV1, workspace, `{"path":"text.txt"}`)
		if meta1.OK || meta1.Code != "unsupported_image" || meta1.Status != tools.StatusInvalidInput {
			t.Fatalf("v1 meta = %+v", meta1)
		}
		s1 := decodeErrorString(t, out1)
		if !strings.Contains(s1, `error_code: unsupported_image`) || !strings.Contains(s1, "path: text.txt\n") {
			t.Fatalf("v1 unsupported_image = %s", s1)
		}

		out2, meta2 := callReadImageWithMeta(t, catalog, tools.ResultFormatV2, workspace, `{"path":"text.txt"}`)
		if meta2.OK || meta2.Code != "unsupported_image" || meta2.Status != tools.StatusInvalidInput {
			t.Fatalf("v2 meta = %+v", meta2)
		}
		s2 := decodeErrorString(t, out2)
		if s2 != `{"error":"unsupported_image","msg":"The file is text/plain; charset=utf-8; png, jpeg, webp and gif are supported"}`+"\n" {
			t.Fatalf("v2 unsupported_image = %s", s2)
		}
	})

	t.Run("image_too_large_file", func(t *testing.T) {
		out1, meta1 := callReadImageWithMeta(t, catalog, tools.ResultFormatV1, workspace, `{"path":"huge.png"}`)
		if meta1.OK || meta1.Code != "image_too_large" || meta1.Status != tools.StatusInvalidInput {
			t.Fatalf("v1 meta = %+v", meta1)
		}
		s1 := decodeErrorString(t, out1)
		if !strings.Contains(s1, `error_code: image_too_large`) || !strings.Contains(s1, "huge.png is larger than 1024 bytes") {
			t.Fatalf("v1 image_too_large = %s", s1)
		}

		out2, meta2 := callReadImageWithMeta(t, catalog, tools.ResultFormatV2, workspace, `{"path":"huge.png"}`)
		if meta2.OK || meta2.Code != "image_too_large" || meta2.Status != tools.StatusInvalidInput {
			t.Fatalf("v2 meta = %+v", meta2)
		}
		s2 := decodeErrorString(t, out2)
		if s2 != `{"error":"image_too_large","msg":"image is larger than 1024 bytes"}`+"\n" {
			t.Fatalf("v2 image_too_large = %s", s2)
		}
	})

	t.Run("image_too_large_stored_ref", func(t *testing.T) {
		refPath := imagestore.RefPrefix + bigRefName
		out1, meta1 := callReadImageWithMeta(t, catalog, tools.ResultFormatV1, workspace, `{"path":`+quoteJSON(refPath)+`}`)
		if meta1.OK || meta1.Code != "image_too_large" {
			t.Fatalf("v1 meta = %+v", meta1)
		}
		if s1 := decodeErrorString(t, out1); !strings.Contains(s1, `error_code: image_too_large`) || !strings.Contains(s1, "the limit is 1024") {
			t.Fatalf("v1 stored too large = %s", s1)
		}

		out2, meta2 := callReadImageWithMeta(t, catalog, tools.ResultFormatV2, workspace, `{"path":`+quoteJSON(refPath)+`}`)
		if meta2.OK || meta2.Code != "image_too_large" {
			t.Fatalf("v2 meta = %+v", meta2)
		}
		if s2 := decodeErrorString(t, out2); s2 != `{"error":"image_too_large","msg":"the image is 4096 bytes; the limit is 1024"}`+"\n" {
			t.Fatalf("v2 stored too large = %s", s2)
		}
	})

	t.Run("image_not_found_stored_ref", func(t *testing.T) {
		refPath := imagestore.RefPrefix + "missing.png"
		out1, meta1 := callReadImageWithMeta(t, catalog, tools.ResultFormatV1, workspace, `{"path":`+quoteJSON(refPath)+`}`)
		if meta1.OK || meta1.Code != "image_not_found" || meta1.Status != tools.StatusNotFound {
			t.Fatalf("v1 meta = %+v", meta1)
		}
		if s1 := decodeErrorString(t, out1); !strings.Contains(s1, `error_code: image_not_found`) {
			t.Fatalf("v1 image_not_found = %s", s1)
		}

		out2, meta2 := callReadImageWithMeta(t, catalog, tools.ResultFormatV2, workspace, `{"path":`+quoteJSON(refPath)+`}`)
		if meta2.OK || meta2.Code != "image_not_found" || meta2.Status != tools.StatusNotFound {
			t.Fatalf("v2 meta = %+v", meta2)
		}
		s2 := decodeErrorString(t, out2)
		if !strings.HasPrefix(s2, `{"error":"image_not_found","msg":"the stored image cannot be read: `) {
			t.Fatalf("v2 image_not_found = %s", s2)
		}
	})

	t.Run("not_a_file", func(t *testing.T) {
		out1, meta1 := callReadImageWithMeta(t, catalog, tools.ResultFormatV1, workspace, `{"path":"subdir"}`)
		if meta1.OK || meta1.Code != "not_a_file" || meta1.Status != tools.StatusInvalidInput {
			t.Fatalf("v1 meta = %+v", meta1)
		}
		if s1 := decodeErrorString(t, out1); !strings.Contains(s1, `error_code: not_a_file`) || !strings.Contains(s1, "subdir is not a regular file") {
			t.Fatalf("v1 not_a_file = %s", s1)
		}

		out2, meta2 := callReadImageWithMeta(t, catalog, tools.ResultFormatV2, workspace, `{"path":"subdir"}`)
		if meta2.OK || meta2.Code != "not_a_file" || meta2.Status != tools.StatusInvalidInput {
			t.Fatalf("v2 meta = %+v", meta2)
		}
		if s2 := decodeErrorString(t, out2); s2 != `{"error":"not_a_file","path":"subdir"}`+"\n" {
			t.Fatalf("v2 not_a_file = %s", s2)
		}
	})

	t.Run("not_found", func(t *testing.T) {
		out1, meta1 := callReadImageWithMeta(t, catalog, tools.ResultFormatV1, workspace, `{"path":"missing.png"}`)
		if meta1.OK || meta1.Code != "not_found" || meta1.Status != tools.StatusNotFound {
			t.Fatalf("v1 meta = %+v", meta1)
		}
		if s1 := decodeErrorString(t, out1); !strings.Contains(s1, `error_code: not_found`) || !strings.Contains(s1, "path: missing.png\n") {
			t.Fatalf("v1 not_found = %s", s1)
		}

		out2, meta2 := callReadImageWithMeta(t, catalog, tools.ResultFormatV2, workspace, `{"path":"missing.png"}`)
		if meta2.OK || meta2.Code != "not_found" || meta2.Status != tools.StatusNotFound {
			t.Fatalf("v2 meta = %+v", meta2)
		}
		if s2 := decodeErrorString(t, out2); s2 != `{"error":"not_found","path":"missing.png"}`+"\n" {
			t.Fatalf("v2 not_found = %s", s2)
		}
	})

	t.Run("path_outside_workspace_H11", func(t *testing.T) {
		out1, meta1 := callReadImageWithMeta(t, catalog, tools.ResultFormatV1, workspace, `{"path":`+quoteJSON(outsideFile)+`}`)
		if meta1.OK || meta1.Code != "path_outside_workspace" {
			t.Fatalf("v1 meta = %+v", meta1)
		}
		s1 := decodeErrorString(t, out1)
		if !strings.Contains(s1, `error_code: path_outside_workspace`) || !strings.Contains(s1, "path: ../secret.png\n") {
			t.Fatalf("v1 path_outside_workspace = %s", s1)
		}

		out2, meta2 := callReadImageWithMeta(t, catalog, tools.ResultFormatV2, workspace, `{"path":`+quoteJSON(outsideFile)+`}`)
		if meta2.OK || meta2.Code != "path_outside_workspace" {
			t.Fatalf("v2 meta = %+v", meta2)
		}
		s2 := decodeErrorString(t, out2)
		wantV2 := `{"error":"path_outside_workspace","path":` + quoteJSON(outsideFile) + "}\n"
		if s2 != wantV2 {
			t.Fatalf("v2 path_outside_workspace = %s, want %s", s2, wantV2)
		}
	})
}
