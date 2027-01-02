package recommend

import (
	"testing"

	"golalink/internal/protocol"
)

func info(source, id, author, title string, length int64) protocol.TrackInfo {
	return protocol.TrackInfo{SourceName: source, Identifier: id, Author: author, Title: title, Length: length}
}

func TestSameRecording(t *testing.T) {
	isrc := func(v protocol.TrackInfo, code string) protocol.TrackInfo { v.ISRC = &code; return v }
	original := info("spotify", "a", "Rick Astley", "Never Gonna Give You Up", 213_000)
	for _, tc := range []struct {
		name string
		a, b protocol.TrackInfo
		want bool
	}{
		{"same identifier", info("youtube", "x", "A", "One", 1), info("youtube", "x", "B", "Two", 9e6), true},
		{"same identifier on another source", info("youtube", "1", "A", "One", 1), info("deezer", "1", "B", "Two", 1), false},
		{"isrc with and without dashes", isrc(info("a", "1", "A", "One", 0), "GB-ARL-93-00135"), isrc(info("b", "2", "B", "Two", 0), "gbarl9300135"), true},
		{"official video", original, info("youtube", "b", "Rick Astley", "Rick Astley - Never Gonna Give You Up (Official Video) [4K Remaster]", 214_000), true},
		{"uploaded by another channel", original, info("youtube", "b", "80s Hits", "Rick Astley - Never Gonna Give You Up (Lyrics)", 212_000), true},
		{"topic channel", original, info("youtube", "b", "Rick Astley - Topic", "Never Gonna Give You Up", 213_000), true},
		{"vevo channel", original, info("youtube", "b", "RickAstleyVEVO", "Never Gonna Give You Up", 213_000), true},
		{"remaster suffix", original, info("spotify", "b", "Rick Astley", "Never Gonna Give You Up - 2022 Remaster", 213_000), true},
		{"unknown length", original, info("youtube", "b", "Rick Astley", "Never Gonna Give You Up", 0), true},
		{"radio edit is a repeat", info("a", "1", "Daft Punk", "Around the World", 429_000), info("b", "2", "Daft Punk", "Around the World (Radio Edit)", 230_000), true},
		{"radio edit suffix", info("a", "1", "Daft Punk", "Around the World", 429_000), info("b", "2", "Daft Punk", "Around the World - Radio Edit", 230_000), true},
		{"remix", original, info("youtube", "b", "Rick Astley", "Never Gonna Give You Up (Dance Remix)", 213_000), false},
		{"live", original, info("youtube", "b", "Rick Astley", "Never Gonna Give You Up (Official Live Video)", 213_000), false},
		{"re-recording", info("a", "1", "Taylor Swift", "Love Story", 235_000), info("a", "2", "Taylor Swift", "Love Story (Taylor's Version)", 235_000), false},
		{"cover by someone else", original, info("youtube", "b", "Barry White", "Never Gonna Give You Up", 213_000), false},
		{"very different length", original, info("youtube", "b", "Rick Astley", "Never Gonna Give You Up", 600_000), false},
		{"featured credit", info("a", "1", "Flume, Kai", "Never Be Like You", 234_000), info("b", "2", "Flume", "Never Be Like You feat. Kai", 235_000), true},
		{"accents and width", info("a", "1", "Beyoncé", "Déjà Vu", 240_000), info("b", "2", "ＢＥＹＯＮＣＥ", "Deja Vu", 240_000), true},
		{"dakuten is kept", info("a", "1", "歌手", "かき", 1), info("b", "2", "歌手", "がき", 1), false},
		{"symbols only", info("a", "1", "Ed Sheeran", "÷", 1), info("b", "2", "Ed Sheeran", "×", 1), false},
		{"unknown artists are not one artist", info("a", "1", "Unknown artist", "Intro", 1), info("b", "2", "Unknown artist", "Intro", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SameRecording(tc.a, tc.b); got != tc.want {
				t.Errorf("got %v, want %v\n%v\n%v", got, tc.want, Names(tc.a), Names(tc.b))
			}
			if SameRecording(tc.a, tc.b) != SameRecording(tc.b, tc.a) {
				t.Error("the comparison depends on the order of its arguments")
			}
		})
	}
}

func TestArtistKey(t *testing.T) {
	for in, want := range map[string]string{
		"The Beatles": "beatles", "Mark Ronson feat. Bruno Mars": "markronson", "Simon & Garfunkel": "simon",
		"AdeleVEVO": "adele", "a-ha - Topic": "aha", "Unknown artist": "", "": "", "The The": "the",
	} {
		if got := ArtistKey(in); got != want {
			t.Errorf("ArtistKey(%q) = %q, want %q", in, got, want)
		}
	}
}
