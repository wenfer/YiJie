package mediautil

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMarshalWriteAndReadNFORoundTrip(t *testing.T) {
	in := NFOData{
		Title:         "盗梦空间",
		OriginalTitle: "Inception",
		SortTitle:     "DaoMengKongJian",
		Plot:          "一个关于梦境窃密者的科幻故事。",
		Year:          2010,
		Premiered:     "2010-07-16",
		Runtime:       148,
		Rating:        8.8,
		MPAA:          "PG-13",
		TMDBID:        "27205",
		DoubanID:      "3541415",
		IMDBID:        "tt1375666",
		Genres:        []string{"科幻", "动作", "悬疑"},
		Studios:       []string{"Warner Bros.", "Syncopy"},
		Tags:          []string{"4K", "Dolby Vision"},
		Season:        1,
		Episode:       2,
		Actors: []NFOActor{
			{Name: "Leonardo DiCaprio", Role: "Cobb", Thumb: "https://example.com/leo.jpg", Order: 0},
			{Name: "Joseph Gordon-Levitt", Role: "Arthur", Order: 1},
		},
	}

	tmp := t.TempDir()
	for _, tc := range []struct {
		root string
		file string
	}{
		{"movie", "movie.nfo"},
		{"tvshow", "tvshow.nfo"},
		{"episodedetails", "ep.nfo"},
	} {
		xmlBytes, err := MarshalNFO(tc.root, in)
		if err != nil {
			t.Fatalf("MarshalNFO(%s) failed: %v", tc.root, err)
		}
		if !strings.Contains(string(xmlBytes), "<"+tc.root+">") {
			t.Fatalf("expected root tag <%s> in XML:\n%s", tc.root, string(xmlBytes))
		}
		target := filepath.Join(tmp, tc.file)
		if err := WriteNFO(target, tc.root, in); err != nil {
			t.Fatalf("WriteNFO(%s) failed: %v", tc.root, err)
		}
		got, err := ReadNFO(target)
		if err != nil {
			t.Fatalf("ReadNFO(%s) failed: %v", tc.root, err)
		}
		if !reflect.DeepEqual(*got, in) {
			t.Fatalf("NFO round-trip mismatch for %s:\ngot:  %+v\nwant: %+v", tc.root, *got, in)
		}
	}
}

func TestCleanStringList(t *testing.T) {
	got := CleanStringList([]string{" 科幻 ", "", "动作", "科幻", "  ", "悬疑 "})
	want := []string{"科幻", "动作", "悬疑"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CleanStringList = %v, want %v", got, want)
	}
	if empty := CleanStringList(nil); empty != nil {
		t.Fatalf("expected nil for empty input, got %v", empty)
	}
}
