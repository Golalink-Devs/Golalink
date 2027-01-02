package recommend

import (
	"regexp"
	"strings"
	"unicode"

	"golalink/internal/protocol"

	"golang.org/x/text/unicode/norm"
)

// The same recording is published under many names: "Artist - Song (Official
// Video)" on YouTube is "Song - Remastered 2011" on Spotify. Everything here
// exists to see through that, while keeping a remix, a live take or a cover
// apart from the original.

var (
	bracketed = regexp.MustCompile(`\(([^()]*)\)|\[([^\[\]]*)\]|【([^【】]*)】|（([^（）]*)）`)
	remaster  = regexp.MustCompile(`\bremaster(ed)?(\s+version)?\b`)
	// cutWords mark a longer or shorter cut of the same recording. A listener who
	// just heard one would call the other a repeat, so they never tell tracks
	// apart and the length is not held against them either.
	cutWords  = regexp.MustCompile(`\b(radio|single|album|extended|original|full)\s+(edit|version|mix|length)\b`)
	cutSuffix = regexp.MustCompile(`\s[-–—]\s(radio|single|album|extended|original|full)\s+(edit|version|mix|length)$`)
	// versionWords mark a different recording, so whatever holds one stays.
	versionWords = regexp.MustCompile(`\b(live|concert|remix(ed)?|mix|bootleg|mashup|rework|flip|dub|acoustic|piano|orchestral|stripped|cover(ed)?|tribute|parody|instrumental|karaoke|demo|edit|sped|slowed|reverb|nightcore|8d|version|ver|sessions?|reprise|unplugged)\b|現場|现场|演唱會|演唱会|翻唱|混音|伴奏|カバー|ライブ|リミックス|歌ってみた`)
	// noiseWords mark a bracket that describes the upload, not the recording.
	noiseWords     = regexp.MustCompile(`\b(official|video|audio|lyrics?|visuali[sz]er|mv|m/v|hd|hq|4k|8k|explicit|clean|feat|ft|featuring|with|prod|full album|topic)\b|歌詞|官方|高音質`)
	remasterSuffix = regexp.MustCompile(`\s[-–—]\s(\d{4}\s+)?(digital(ly)?\s+)?remaster(ed)?(\s+version)?(\s+\d{4})?$`)
	featCredit     = regexp.MustCompile(`\s(feat|ft|featuring)\b\.?\s[^(\[【]*`)
	uploadSuffix   = regexp.MustCompile(`\s*[-–—|]?\s*\b(official\s+(music\s+|lyrics?\s+|hd\s+)?(video|audio)|lyrics?\s+video|music\s+video|with\s+lyrics|official\s+mv)\s*$`)
	titleSeparator = regexp.MustCompile(`\s[-–—]\s`)
	topicSuffix    = regexp.MustCompile(`\s-\stopic$`)
	artistJoin     = regexp.MustCompile(`\s*(,|;|、|&|×|\s(feat|ft|featuring|with|vs|x|and)\b\.?\s)\s*`)
)

// fold lower-cases text and removes the differences that are only typography:
// full-width letters and Latin accents. Marks outside the Latin range are kept,
// because dropping them would turn が into か.
func fold(s string) string {
	s = strings.Map(func(r rune) rune {
		if r >= 0x0300 && r <= 0x036F {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFKD.String(s))
	return strings.TrimSpace(norm.NFC.String(s))
}

// words keeps letters, digits and marks, separated by single spaces.
func words(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	}), " ")
}

// stripped folds a title and removes what describes the upload or the cut. It
// keeps the separators, so "Artist - Song" can still be split.
func stripped(s string) string {
	s = bracketed.ReplaceAllStringFunc(fold(s), func(group string) string {
		// "(Kai Remix Radio Edit)" and "(Live, Remastered)" are still a remix and
		// a live take once the part that does not matter is gone.
		rest := cutWords.ReplaceAllString(remaster.ReplaceAllString(group, " "), " ")
		if !versionWords.MatchString(rest) && (rest != group || noiseWords.MatchString(group)) {
			return " "
		}
		return group
	})
	s = strings.Join(strings.Fields(s), " ")
	return cutSuffix.ReplaceAllString(remasterSuffix.ReplaceAllString(s, ""), "")
}

func cleanTitle(s string) string {
	out := stripped(s)
	out = uploadSuffix.ReplaceAllString(out, "")
	// A guest is not part of the title, but "feat. Kai (Remix)" and "feat. Kai
	// Remix" say more than who the guest is.
	out = featCredit.ReplaceAllStringFunc(out, func(credit string) string {
		if versionWords.MatchString(credit) {
			return credit
		}
		return " "
	})
	if w := words(out); w != "" {
		return w
	}
	// A title made only of symbols or only of a bracket is still a title.
	if w := words(fold(s)); w != "" {
		return w
	}
	return fold(s)
}

// cleanArtist reduces a credit to its first name, which is the part services
// agree on.
func cleanArtist(s string) string {
	s = topicSuffix.ReplaceAllString(fold(s), "")
	s = strings.TrimSpace(strings.TrimSuffix(s, "vevo"))
	if loc := artistJoin.FindStringIndex(s); loc != nil && loc[0] > 0 {
		s = s[:loc[0]]
	}
	w := words(s)
	if rest := strings.TrimPrefix(w, "the "); rest != "" {
		w = rest
	}
	if w == "unknown artist" || w == "unknown" {
		return ""
	}
	return w
}

// compact drops spaces, so "RickAstleyVEVO" and "Rick Astley" are one artist.
func compact(s string) string { return strings.ReplaceAll(s, " ", "") }

// ArtistKey is a comparable form of an artist credit. It is empty when the
// credit names nobody.
func ArtistKey(author string) string { return compact(cleanArtist(author)) }

// Name is one reading of who made a track and what it is called.
type Name struct{ Artist, Title string }

// Names returns the readings of a track, most likely first. A video title such
// as "Artist - Song" from an unrelated channel has two: the channel with the
// whole title, and the two halves of the title.
func Names(info protocol.TrackInfo) []Name {
	artist := cleanArtist(info.Author)
	whole := Name{artist, cleanTitle(info.Title)}
	title := stripped(info.Title)
	loc := titleSeparator.FindStringIndex(title)
	if loc == nil {
		return []Name{whole}
	}
	split := Name{cleanArtist(title[:loc[0]]), cleanTitle(title[loc[1]:])}
	if split.Artist == "" || split.Title == "" {
		return []Name{whole}
	}
	if compact(split.Artist) == compact(artist) {
		return []Name{split}
	}
	return []Name{whole, split}
}

// lengthTolerance allows for the intro of a video over the album version, and is
// small enough to keep an extended mix apart.
const lengthTolerance = 20_000

// identity is everything that can show two tracks to be the same.
type identity struct {
	id, isrc string
	names    []Name // compacted
	length   int64
	cut      bool
}

func identify(info protocol.TrackInfo) identity {
	v := identity{id: info.SourceName + "\x00" + info.Identifier, length: info.Length, cut: cutWords.MatchString(fold(info.Title))}
	if info.ISRC != nil {
		v.isrc = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(*info.ISRC), "-", ""))
	}
	for _, n := range Names(info) {
		v.names = append(v.names, Name{compact(n.Artist), compact(n.Title)})
	}
	return v
}

func (a identity) same(b identity) bool {
	if a.id == b.id || (a.isrc != "" && a.isrc == b.isrc) {
		return true
	}
	if !a.cut && !b.cut && a.length > 0 && b.length > 0 && max(a.length-b.length, b.length-a.length) > lengthTolerance {
		return false
	}
	for _, x := range a.names {
		for _, y := range b.names {
			if x.Artist != "" && x.Title != "" && x == y {
				return true
			}
		}
	}
	return false
}

// SameRecording reports whether two tracks are the same song by the same artist,
// whatever service each came from.
func SameRecording(a, b protocol.TrackInfo) bool { return identify(a).same(identify(b)) }

// picker collects results, refusing repeats and too much of one artist.
type picker struct {
	limit, perArtist int
	seen             []identity
	artists          map[string]int
	tracks           []*protocol.Track
}

// newPicker starts with the seeds counted against their artists. A client on
// autoplay asks for one track at a time, so a limit that only looked at the
// answer would let one artist follow themselves forever.
func newPicker(limit, perArtist int, seeds, exclude []*protocol.Track) *picker {
	p := &picker{limit: limit, perArtist: perArtist, artists: map[string]int{}, tracks: []*protocol.Track{}}
	for _, t := range seeds {
		v := identify(t.Info)
		p.seen = append(p.seen, v)
		for a := range v.credits() {
			p.artists[a]++
		}
	}
	for _, t := range exclude {
		p.seen = append(p.seen, identify(t.Info))
	}
	return p
}

// credits are the artists of every reading of a track, so that uploads of one
// artist by different channels share a limit.
func (a identity) credits() map[string]bool {
	out := map[string]bool{}
	for _, n := range a.names {
		if n.Artist != "" {
			out[n.Artist] = true
		}
	}
	return out
}

func (p *picker) full() bool { return len(p.tracks) >= p.limit }

// accept adds a track unless it repeats something or its artist has had its
// share.
func (p *picker) accept(t *protocol.Track) bool {
	if p.full() || t == nil || t.Encoded == "" || t.Info.IsStream {
		return false
	}
	v := identify(t.Info)
	for _, s := range p.seen {
		if s.same(v) {
			return false
		}
	}
	credits := v.credits()
	for a := range credits {
		if p.artists[a] >= p.perArtist {
			return false
		}
	}
	for a := range credits {
		p.artists[a]++
	}
	p.seen = append(p.seen, v)
	p.tracks = append(p.tracks, t)
	return true
}
