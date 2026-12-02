package mediautil

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
)

// NFOData represents unified movie/tvshow/episode NFO fields (Kodi/Jellyfin compatible).
type NFOData struct {
	Title         string   `xml:"title"`
	OriginalTitle string   `xml:"originaltitle,omitempty"`
	SortTitle     string   `xml:"sorttitle,omitempty"`
	Plot          string   `xml:"plot,omitempty"`
	Year          int      `xml:"year,omitempty"`
	Premiered     string   `xml:"premiered,omitempty"`
	Runtime       int      `xml:"runtime,omitempty"` // minutes
	Rating        float64  `xml:"rating,omitempty"`
	MPAA          string   `xml:"mpaa,omitempty"`
	TMDBID        string   `xml:"tmdbid,omitempty"`
	DoubanID      string   `xml:"doubanid,omitempty"`
	IMDBID        string   `xml:"imdbid,omitempty"`
	Genres        []string `xml:"genre,omitempty"`
	Studios       []string `xml:"studio,omitempty"`
	Tags          []string `xml:"tag,omitempty"`
	Season        int      `xml:"season,omitempty"`
	Episode       int      `xml:"episode,omitempty"`
	Actors        []NFOActor `xml:"actor,omitempty"`
}

type NFOActor struct {
	Name  string `xml:"name"`
	Role  string `xml:"role,omitempty"`
	Thumb string `xml:"thumb,omitempty"`
	Order int    `xml:"order,omitempty"`
}

// ReadNFO attempts to parse an XML NFO file (<movie>, <tvshow>, or <episodedetails>).
func ReadNFO(path string) (*NFOData, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var data NFOData
	if err := xml.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	data.Title = strings.TrimSpace(data.Title)
	data.Plot = strings.TrimSpace(data.Plot)
	return &data, nil
}

// FindSidecarNFO returns the matching NFO path if present alongside a media file.
func FindSidecarNFO(mediaPath string) string {
	dir := filepath.Dir(mediaPath)
	base := filepath.Base(mediaPath)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	for _, cand := range []string{
		filepath.Join(dir, stem+".nfo"),
		filepath.Join(dir, "movie.nfo"),
	} {
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return ""
}

// WriteNFO writes a Kodi/Jellyfin compatible NFO file atomically.
func WriteNFO(path, rootElement string, data NFOData) error {
	type movieNFO struct {
		XMLName xml.Name `xml:"movie"`
		NFOData
	}
	type tvshowNFO struct {
		XMLName xml.Name `xml:"tvshow"`
		NFOData
	}
	type episodeNFO struct {
		XMLName xml.Name `xml:"episodedetails"`
		NFOData
	}
	var payload any
	switch rootElement {
	case "tvshow":
		payload = tvshowNFO{NFOData: data}
	case "episodedetails":
		payload = episodeNFO{NFOData: data}
	default:
		payload = movieNFO{NFOData: data}
	}
	b, err := xml.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	content := append([]byte(xml.Header), b...)
	content = append(content, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, content, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
