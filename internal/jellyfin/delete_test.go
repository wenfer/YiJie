package jellyfin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/telemetry"
)

func TestJellyfinDeletePermissionsAndEndpoints(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	events := telemetry.NewEventStore(d.DB, nil)
	authSvc := auth.NewService(d.DB, cfg)
	libSvc := library.NewService(d.DB, cfg, events)
	jf := NewServer(d.DB, cfg, authSvc, events, nil)
	jf.SetLibraryService(libSvc)

	adminUser, err := authSvc.CreateUser(ctx, "admin", "pass1234", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authSvc.CreateUser(ctx, "viewer", "pass1234", auth.RoleUser); err != nil {
		t.Fatal(err)
	}
	editorUser, err := authSvc.CreateUser(ctx, "editor", "pass1234", auth.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	if err := authSvc.SetUserCanDelete(ctx, editorUser.ID, true); err != nil {
		t.Fatal(err)
	}

	root := filepath.Join(tmp, "movies")
	folder1 := filepath.Join(root, "Film1")
	folder2 := filepath.Join(root, "Film2")
	folder3 := filepath.Join(root, "Film3")
	for _, dir := range []string{folder1, folder2, folder3} {
		_ = os.MkdirAll(dir, 0o755)
	}
	file1 := filepath.Join(folder1, "Film1.mkv")
	file2 := filepath.Join(folder2, "Film2.mkv")
	file3 := filepath.Join(folder3, "Film3.mkv")
	for _, f := range []string{file1, file2, file3} {
		_ = os.WriteFile(f, []byte("video"), 0o644)
	}

	lib, err := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{root})
	if err != nil {
		t.Fatal(err)
	}
	sum, err := libSvc.ScanLibrary(ctx, lib.ID, false)
	if err != nil || sum.Added != 3 {
		t.Fatalf("scan failed: sum=%+v err=%v", sum, err)
	}

	lookupID := func(fp string) string {
		var id string
		if err := d.QueryRow(`SELECT item_id FROM media_sources WHERE file_path = ?`, fp).Scan(&id); err != nil {
			t.Fatalf("lookup %s: %v", fp, err)
		}
		return id
	}
	id1 := lookupID(file1)
	id2 := lookupID(file2)
	id3 := lookupID(file3)

	ts := httptest.NewServer(jf)
	defer ts.Close()

	login := func(username string) AuthResult {
		resp, err := http.Post(ts.URL+"/Users/AuthenticateByName", "application/json",
			bytes.NewBufferString(`{"Username":"`+username+`","Pw":"pass1234"}`))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s failed: resp=%v err=%v", username, resp, err)
		}
		defer resp.Body.Close()
		var ar AuthResult
		if err := json.NewDecoder(resp.Body).Decode(&ar); err != nil {
			t.Fatal(err)
		}
		return ar
	}

	doReq := func(method, path, token string) *http.Response {
		req, _ := http.NewRequest(method, ts.URL+path, nil)
		req.Header.Set("X-Emby-Token", token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	adminAuth := login("admin")
	viewerAuth := login("viewer")
	editorAuth := login("editor")

	// Check UserPolicy.EnableContentDeletion
	if !adminAuth.User.Policy.EnableContentDeletion {
		t.Fatalf("expected admin EnableContentDeletion=true")
	}
	if viewerAuth.User.Policy.EnableContentDeletion {
		t.Fatalf("expected viewer EnableContentDeletion=false")
	}
	if !editorAuth.User.Policy.EnableContentDeletion {
		t.Fatalf("expected editor EnableContentDeletion=true")
	}

	// Check CanDelete in BaseItemDto for viewer vs editor
	respViewerItem := doReq("GET", "/Items/"+id1, viewerAuth.AccessToken)
	var dtoViewer BaseItemDto
	_ = json.NewDecoder(respViewerItem.Body).Decode(&dtoViewer)
	respViewerItem.Body.Close()
	if dtoViewer.CanDelete {
		t.Fatalf("expected viewer CanDelete=false")
	}

	respEditorItem := doReq("GET", "/Items/"+id1, editorAuth.AccessToken)
	var dtoEditor BaseItemDto
	_ = json.NewDecoder(respEditorItem.Body).Decode(&dtoEditor)
	respEditorItem.Body.Close()
	if !dtoEditor.CanDelete {
		t.Fatalf("expected editor CanDelete=true")
	}

	// Viewer cannot delete -> 403 Forbidden, files untouched
	respForbidden := doReq("DELETE", "/Items/"+id1, viewerAuth.AccessToken)
	respForbidden.Body.Close()
	if respForbidden.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer delete, got %d", respForbidden.StatusCode)
	}
	if _, err := os.Stat(file1); err != nil {
		t.Fatalf("file1 should remain after 403: %v", err)
	}

	// Editor with permission deletes id1 + containing folder1 -> 204
	respEditorDel := doReq("DELETE", "/Items/"+id1, editorAuth.AccessToken)
	respEditorDel.Body.Close()
	if respEditorDel.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 for editor delete, got %d", respEditorDel.StatusCode)
	}
	if _, err := os.Stat(folder1); !os.IsNotExist(err) {
		t.Fatalf("expected folder1 deleted, stat err=%v", err)
	}

	// Admin deletes id2 via /Users/{userId}/Items/{itemId}?deleteFolder=false -> keeps folder2
	respNoFolder := doReq("DELETE", "/Users/"+adminUser.ID+"/Items/"+id2+"?deleteFolder=false", adminAuth.AccessToken)
	respNoFolder.Body.Close()
	if respNoFolder.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", respNoFolder.StatusCode)
	}
	if _, err := os.Stat(file2); !os.IsNotExist(err) {
		t.Fatalf("expected file2 removed, err=%v", err)
	}
	if _, err := os.Stat(folder2); err != nil {
		t.Fatalf("expected folder2 kept when deleteFolder=false: %v", err)
	}

	// Admin batch deletes /Items?Ids=id3,id1 (including already deleted id1) -> 204, removes folder3
	respBatch := doReq("DELETE", "/Items?Ids="+id3+","+id1, adminAuth.AccessToken)
	respBatch.Body.Close()
	if respBatch.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 for batch delete, got %d", respBatch.StatusCode)
	}
	if _, err := os.Stat(folder3); !os.IsNotExist(err) {
		t.Fatalf("expected folder3 removed, err=%v", err)
	}

	// Missing item returns 404
	respMissing := doReq("DELETE", "/Items/does-not-exist", adminAuth.AccessToken)
	respMissing.Body.Close()
	if respMissing.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for nonexistent item, got %d", respMissing.StatusCode)
	}
}
