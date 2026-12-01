package localindex

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

const sz = string(rune(0xdf))

func put(t *testing.T, x *Index, id, owner int, text string) {
	require.NoError(t, x.Put(context.Background(), Doc{ID: id, Owner: owner, Version: fmt.Sprint("v", id), Done: true}, text))
}

func found(t *testing.T, x *Index, owner int, query string) []int {
	ids := []int{}
	require.NoError(t, x.Search(context.Background(), owner, query, 2, func(hits []Hit) (bool, error) {
		for _, h := range hits {
			ids = append(ids, h.ID)
		}
		return true, nil
	}), query)
	return ids
}

func TestGermanWords(t *testing.T) {
	x, err := Open(filepath.Join(t.TempDir(), "search"), "")
	require.NoError(t, err)
	defer x.Close()

	put(t, x, 1, 1, "Die Stromrechnung der Müller Stra"+sz+"enbau GmbH vom März")
	put(t, x, 2, 1, "Haftpflichtversicherungsgesellschaft,\nGrö"+sz+"enänderung")
	put(t, x, 3, 1, "Zeile eins\n  Zeile   zwei mit 50 % und \"Zitat\" und GRÜSSE AUS KÖLN")
	// As macOS writes umlauts, a ligature and a soft hyphen.
	put(t, x, 4, 1, "Übergabe der Schlüssel, ﬁnal, Wasser"+string(rune(0xad))+"zähler")
	put(t, x, 5, 1, "Aktuelle Steuerung erneuert, der Bauer")
	put(t, x, 6, 1, "Steuererklärung, Steuerüberweisung, Neueröffnung, Mu\u0308nzen")
	put(t, x, 7, 1, "STROMABSCHLAG MUELLER, Steuerrueckzahlung")
	put(t, x, 8, 1, "Ein Rohr mit 19 Zoll, abc def")

	for query, want := range map[string][]int{
		"rechnung":            {1}, // the middle of a compound
		"Versicherung":        {2},
		"stra" + sz + "e":     {1},
		"STRASSE":             {1},
		"müller":              {1, 7}, // also where the text writes it out
		"mueller":             {1, 7},
		"mu\u0308ller":        {1, 7},
		"MÜLLER":              {1, 7},
		"muller":              {1},
		"Müller Rechnung":     {1},
		"Müller Gesellschaft": {}, // every word has to be there
		"änderung":            {2},
		"aenderung":           {2},
		"grösse":              {2},
		"eins zeile zwei":     {3},
		`"zeile zwei mit"`:    {3}, // white space does not matter
		`"zeile mit"`:         {},
		`zei"lle`:             {},
		"grüsse":              {3},
		"gruesse köln":        {3},
		"übergabe":            {4},
		"uebergabe":           {4},
		"final":               {4},
		"wasserzähler":        {4},
		"Steuererklaerung":    {6}, // only one of the two is an umlaut
		"Steuererklärung":     {6},
		"Steuerueberweisung":  {6},
		"Neueroeffnung":       {6},
		"Muenzen":             {6},
		"steuerrückzahlung":   {7},
		`"steuererklaerung, steuerueberweisung, neueroeffnung, muenzen"`: {}, // too many places to try all
		`"steuererklärung, steuerüberweisung, neueröffnung, münzen"`:     {6},
		"öl rohr":                {8}, // too short, also written out
		"19\uff02 zoll":          {8},
		"\uff02abc def\uff02":    {8},
		"\uff02abc\uff02 OR def": {8},
		"steuerung":              {5}, // "ue" that is no umlaut
		"euerung":                {5},
		"bauer":                  {5},
		"ab":                     {}, // too short for the index
		"ab final":               {4},
		"":                       {},
		`" "`:                    {},
		`AND OR NOT NEAR(`:       {},
		`final* ^text: {text}`:   {},
		"a' OR 1=1 --":           {},
	} {
		require.ElementsMatch(t, want, found(t, x, 1, query), query)
	}
	require.Empty(t, found(t, x, 2, "rechnung"), "somebody else's file")
}

func TestPutReplacesAndDeleteForgets(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "sea rch?%20&#x")
	x, err := Open(dir, mainDB(t))
	require.NoError(t, err)

	put(t, x, 7, 1, "first version")
	put(t, x, 7, 1, "second one")
	require.Empty(t, found(t, x, 1, "first"))
	require.Equal(t, []int{7}, found(t, x, 1, "second"))
	put(t, x, 9, 1, "")

	docs, err := x.Docs(ctx, 0, 8, 10)
	require.NoError(t, err)
	require.Equal(t, map[int]Doc{7: {ID: 7, Owner: 1, Version: "v7", Done: true}}, docs)
	docs, err = x.Docs(ctx, 0, 100, 1)
	require.NoError(t, err)
	require.Contains(t, docs, 7)
	require.Len(t, docs, 1, "the first ones")
	files, err := x.Files(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, files)
	require.FileExists(t, filepath.Join(dir, fileName))
	require.Positive(t, x.Size())

	// It is kept between runs, and a broken one is made again.
	require.NoError(t, x.Close())
	x, err = Open(dir, mainDB(t))
	require.NoError(t, err)
	require.Equal(t, []int{7}, found(t, x, 1, "second"))
	require.NoError(t, x.Delete(ctx, 7))
	require.Empty(t, found(t, x, 1, "second"))
	require.NoError(t, x.Close())

	broken, err := os.OpenFile(filepath.Join(dir, fileName), os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = broken.WriteAt([]byte(strings.Repeat("no database ", 1000)), 100)
	require.NoError(t, err)
	require.NoError(t, broken.Close())
	x, err = Open(dir, mainDB(t))
	require.NoError(t, err)
	put(t, x, 7, 1, "made again")
	require.Equal(t, []int{7}, found(t, x, 1, "again"))

	_, err = x.db.Exec("PRAGMA user_version = 99")
	require.NoError(t, err)
	require.NoError(t, x.Close())
	x, err = Open(dir, mainDB(t))
	require.NoError(t, err)
	require.Empty(t, found(t, x, 1, "again"), "an index of another version")
	require.NoError(t, x.Close())

	require.NoError(t, Remove(dir, ""))
	require.NoDirExists(t, dir)
	require.NoError(t, Remove(dir, ""))
}

// What is deleted does not take space on the disk for ever, and each step is a small one.
func TestShrink(t *testing.T) {
	ctx := context.Background()
	x, err := Open(filepath.Join(t.TempDir(), "search"), "")
	require.NoError(t, err)
	defer x.Close()
	ids := make([]int, 40)
	for i := range ids {
		ids[i] = i + 1
		put(t, x, ids[i], 1, strings.Repeat(fmt.Sprint("text ", i, " "), 20000))
	}
	size := func() int {
		_, err := x.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
		require.NoError(t, err)
		return int(x.Size())
	}
	full := size()
	require.NoError(t, x.Delete(ctx, ids...))
	for more, before := true, full; more; {
		more, err = x.Shrink(ctx)
		require.NoError(t, err)
		after := size()
		require.Greater(t, after, before-2*shrinkPages*4096)
		before = after
	}
	require.Less(t, size(), full/20, "also the words are gone")
}

func mainDB(t *testing.T) string {
	path := filepath.Join(t.TempDir(), "main.db")
	require.NoError(t, os.WriteFile(path, []byte("main"), 0600))
	return path
}

// Only what was made here is used or deleted, whatever the path says.
func TestForeignFilesStay(t *testing.T) {
	for name, prepare := range map[string]func(dir, index, main string) error{
		"another file": func(_, index, _ string) error { return os.WriteFile(index, []byte(strings.Repeat("x", 5000)), 0600) },
		"another database": func(_, index, _ string) error {
			db, err := sql.Open("sqlite", index)
			require.NoError(t, err)
			_, err = db.Exec("CREATE TABLE users (id)")
			require.NoError(t, err)
			return db.Close()
		},
		"link":      func(_, index, main string) error { return os.Symlink(main, index) },
		"hard link": func(_, index, main string) error { return os.Link(main, index) },
		"log":       func(_, index, _ string) error { return os.WriteFile(index+"-wal", []byte("x"), 0600) },
		"folder": func(dir, _, main string) error {
			if err := os.Remove(dir); err != nil {
				return err
			}
			other := filepath.Join(filepath.Dir(dir), "other")
			x, err := Open(other, "")
			if err != nil {
				return err
			}
			_ = x.Close()
			return os.Symlink(other, dir)
		},
	} {
		// The main database even carries the mark, so that the other checks are what stops it.
		ours := filepath.Join(t.TempDir(), "ours")
		x, err := Open(ours, "")
		require.NoError(t, err)
		require.NoError(t, x.Close())
		main := filepath.Join(ours, fileName)
		dir := filepath.Join(t.TempDir(), "search")
		require.NoError(t, os.Mkdir(dir, 0700))
		require.NoError(t, prepare(dir, filepath.Join(dir, fileName), main), name)
		state := func() string {
			var all strings.Builder
			for _, d := range []string{dir, ours} {
				files, err := os.ReadDir(d)
				require.NoError(t, err)
				for _, f := range files {
					raw, _ := os.ReadFile(filepath.Join(d, f.Name()))
					fmt.Fprintf(&all, "%s %x\n", f.Name(), sha256.Sum256(raw))
				}
			}
			return all.String()
		}
		before := state()
		require.ErrorIs(t, Remove(dir, main), ErrForeign, name)
		_, err = Open(dir, main)
		require.ErrorIs(t, err, ErrForeign, name)
		require.Equal(t, before, state(), name)
	}

	// Its own index, but a file for backup programs that somebody else wrote.
	dir := filepath.Join(t.TempDir(), "search")
	require.NoError(t, os.Mkdir(dir, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, cacheTag), []byte("mine"), 0600))
	x, err := Open(dir, "")
	require.NoError(t, err)
	require.NoError(t, x.Close())
	require.NoError(t, Remove(dir, ""))
	raw, err := os.ReadFile(filepath.Join(dir, cacheTag))
	require.NoError(t, err)
	require.Equal(t, "mine", string(raw))
}

func TestExcerpt(t *testing.T) {
	for query, want := range map[string]string{
		"rechnung müller": "Die Strom<em>rechnung</em> der <em>Müller</em> Stra" + sz + "enbau GmbH",
		"strasse":         "Die Stromrechnung der Müller <em>Stra" + sz + "e</em>nbau GmbH",
		"mueller":         "Die Stromrechnung der <em>Müller</em> Stra" + sz + "enbau GmbH",
	} {
		require.Equal(t, want, excerpt("Die Stromrechnung\n\tder Müller <em>Stra"+sz+"enbau</em> GmbH", terms(query)), query)
	}
	require.Equal(t, "der <em>Schlüssel</em> da", excerpt("der Schlüssel da", terms("schlüssel")))

	long := strings.Repeat("öäü"+sz+" ", 5000) + "Nadel" + strings.Repeat(" öäü"+sz, 5000)
	got := excerpt(long, terms("nadel"))
	require.Contains(t, got, "<em>Nadel</em>")
	require.True(t, strings.HasPrefix(got, "...") && strings.HasSuffix(got, "..."))
	require.True(t, utf8.ValidString(got))
	require.Less(t, len(got), 800)
	require.Equal(t, "nothing here", excerpt("nothing here", terms("nadel")))
	require.Empty(t, excerpt("", terms("nadel")))

	// What is left out of the folded text can be of any length.
	require.Equal(t, "Mu\u0308ller <em>Schlu\u0308ssel</em>", excerpt("Mu\u0308ller Schlu\u0308ssel", terms("schlüssel")))
	for _, nothing := range []string{string(softHyphen), "\u0301", "\x00"} {
		nothing = strings.Repeat(nothing, 100000)
		for text, query := range map[string]string{"Wasser" + nothing + "zähler": "wasserzähler", "wort" + nothing: "wort", "a" + nothing + " wort": "wort"} {
			got := excerpt(text, terms(query))
			require.Less(t, len(got), 2000)
			require.Regexp(t, "(?s)<em>(Wasser.*zähler|wort.*)</em>", got)
			require.True(t, utf8.ValidString(got))
		}
	}
}

func FuzzExcerpt(f *testing.F) {
	f.Add("der Schlüssel "+sz+"ﬃ x", "schl")
	f.Fuzz(func(t *testing.T, text, query string) {
		folded, pos := fold(text)
		require.Len(t, pos, len(folded)+1)
		require.True(t, utf8.ValidString(folded))
		require.Less(t, len(excerpt(text, terms(query))), 12000)
		for _, word := range terms(query) {
			require.NotContains(t, strings.Join(word, ""), `"`)
		}
	})
}
