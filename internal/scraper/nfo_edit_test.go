package scraper

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/mediautil"
)

func TestEditMetadataFullNFOAndPreview(t *testing.T) {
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

	mediaDir := filepath.Join(tmp, "movies")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	moviePath := filepath.Join(mediaDir, "Inception.2010.mkv")
	if err := os.WriteFile(moviePath, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}

	libSvc := library.NewService(d.DB, cfg, nil)
	lib, err := libSvc.CreateLibrary(ctx, "电影", library.TypeMovie, []string{mediaDir})
	if err != nil {
		t.Fatal(err)
	}
	sum, err := libSvc.ScanLibrary(ctx, lib.ID, true)
	if err != nil || len(sum.NewItemIDs) == 0 {
		t.Fatalf("ScanLibrary failed: sum=%+v err=%v", sum, err)
	}
	itemID := sum.NewItemIDs[0]

	scr := NewService(d.DB, cfg, nil, &fakeProvider{})

	title := "盗梦空间（修正版）"
	orig := "Inception"
	sortTitle := "DaoMengKongJian"
	overview := "手写 NFO 简介内容。"
	year := 2010
	premiered := "2010-07-16"
	runtimeMin := 148
	rating := 9.1
	mpaa := "PG-13"
	tmdbID := "27205"
	doubanID := "3541415"
	imdbID := "tt1375666"
	genres := []string{"科幻", "动作"}
	studios := []string{"Warner Bros."}
	tags := []string{"4K", "HDR"}
	actors := []Actor{
		{Name: "Leonardo DiCaprio", Character: "Cobb", Thumb: "https://example.com/leo.jpg", Order: 0},
		{Name: "Ellen Page", Character: "Ariadne", Order: 1},
	}

	if err := scr.EditMetadata(ctx, itemID, EditableMetadata{
		Title:           &title,
		OriginalTitle:   &orig,
		SortTitle:       &sortTitle,
		Overview:        &overview,
		Year:            &year,
		PremiereDate:    &premiered,
		RuntimeMinutes:  &runtimeMin,
		CommunityRating: &rating,
		OfficialRating:  &mpaa,
		TMDBID:          &tmdbID,
		DoubanID:        &doubanID,
		IMDBID:          &imdbID,
		Genres:          &genres,
		Studios:         &studios,
		Tags:            &tags,
		Actors:          &actors,
		LockEdited:      true,
	}); err != nil {
		t.Fatalf("EditMetadata failed: %v", err)
	}

	snap, err := scr.BuildItemNFO(ctx, itemID)
	if err != nil {
		t.Fatalf("BuildItemNFO failed: %v", err)
	}
	expectedNFO := filepath.Join(mediaDir, "Inception.2010.nfo")
	if !snap.ExistsOnDisk || snap.TargetPath != expectedNFO {
		t.Fatalf("expected NFO persisted at %s, got exists=%v path=%s", expectedNFO, snap.ExistsOnDisk, snap.TargetPath)
	}
	if !strings.Contains(snap.DiskXML, "<doubanid>3541415</doubanid>") || !strings.Contains(snap.DiskXML, "<runtime>148</runtime>") {
		t.Fatalf("unexpected DiskXML:\n%s", snap.DiskXML)
	}
	if snap.PreviewXML != snap.DiskXML {
		t.Fatalf("expected PreviewXML to match DiskXML")
	}

	parsed, err := mediautil.ReadNFO(expectedNFO)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Title != title || parsed.OriginalTitle != orig || parsed.SortTitle != sortTitle ||
		parsed.Year != year || parsed.Premiered != premiered || parsed.Runtime != runtimeMin ||
		parsed.Rating != rating || parsed.MPAA != mpaa || parsed.TMDBID != tmdbID ||
		parsed.DoubanID != doubanID || parsed.IMDBID != imdbID || len(parsed.Actors) != 2 ||
		parsed.Actors[0].Name != "Leonardo DiCaprio" || len(parsed.Tags) != 2 {
		t.Fatalf("parsed NFO mismatch: %+v", parsed)
	}

	// Verify actors can be cleared cleanly.
	emptyActors := []Actor{}
	writeTrue := true
	if err := scr.EditMetadata(ctx, itemID, EditableMetadata{Actors: &emptyActors, WriteNFO: &writeTrue}); err != nil {
		t.Fatalf("clear actors failed: %v", err)
	}
	if got := scr.ListItemActors(ctx, itemID); len(got) != 0 {
		t.Fatalf("expected 0 actors after clearing, got %+v", got)
	}
}

func TestNormalizeRating(t *testing.T) {
	cases := []struct {
		in   float64
		want float64
	}{
		{7.812, 7.8},
		{7.856, 7.9},
		{0, 0},
		{-1.5, 0},
		{12.345, 10},
		{math.NaN(), 0},
		{math.Inf(1), 0},
	}
	for _, tc := range cases {
		if got := normalizeRating(tc.in); got != tc.want {
			t.Fatalf("normalizeRating(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}
