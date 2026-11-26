package qbtapi

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"fmt"
	"maps"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Fuzz tests of the parsers of untrusted input (no server needed): no input makes them panic, and on the valid
// inputs they agree with an independent reference or with themselves. `go test` runs their seed corpus (the
// f.Add values and testdata/fuzz/<name>, where `go test -fuzz` records the inputs it finds failing); run
// `go test -run '^$' -fuzz '^FuzzName$' -fuzztime 5m` to fuzz one of them.

// encodeBencode encodes a value decoded by decodeBencode (sorted dictionary keys): the canonical bencoding,
// so that encodeBencode(decodeBencode(data)) gives data back for canonical data.
func encodeBencode(value any) []byte {
	switch typed := value.(type) {
	case int64:
		return []byte("i" + strconv.FormatInt(typed, 10) + "e")
	case string:
		return []byte(strconv.Itoa(len(typed)) + ":" + typed)
	case []any:
		encoded := []byte("l")
		for _, item := range typed {
			encoded = append(encoded, encodeBencode(item)...)
		}
		return append(encoded, 'e')
	case map[string]any:
		encoded := []byte("d")
		for _, key := range slices.Sorted(maps.Keys(typed)) {
			encoded = append(encoded, encodeBencode(key)...)
			encoded = append(encoded, encodeBencode(typed[key])...)
		}
		return append(encoded, 'e')
	}
	panic(fmt.Sprintf("encodeBencode: unexpected %T", value))
}

// referenceInfoHashes computes the info hashes of a canonical .torrent file (ok false for any other input) from
// its decoded content: the info dictionary is encoded back, then hashed as libtorrent does (BEP 3 and BEP 52).
func referenceInfoHashes(data []byte) (hashes InfoHashes, ok bool) {
	decoded, err := decodeBencode(data)
	if err != nil {
		return
	}
	root, isDict := decoded.(map[string]any)
	if !isDict {
		return
	}
	info, isDict := root["info"].(map[string]any)
	if !isDict {
		return
	}
	raw := encodeBencode(info)
	metaVersion, _ := info["meta version"].(int64) // anything but an integer is version 1
	if metaVersion > 2 {
		return
	}
	_, hasFiles := info["files"].([]any)
	_, hasLength := info["length"]
	if metaVersion == 2 {
		v2 := sha256.Sum256(raw)
		hashes.V2 = hex.EncodeToString(v2[:])
	}
	if metaVersion != 2 || hasFiles || hasLength {
		v1 := sha1.Sum(raw)
		hashes.V1 = hex.EncodeToString(v1[:])
	}
	ok = true
	return
}

func FuzzTorrentFileInfoHashes(f *testing.F) {
	// the fixture torrents, their truncations and a few info dictionaries of every kind
	paths, _ := filepath.Glob(filepath.Join("testdata", "torrents", "*.torrent"))
	for _, path := range paths {
		if data, err := os.ReadFile(path); err == nil {
			f.Add(data)
			f.Add(data[:len(data)/2])
		}
	}
	data, _ := generatedTorrentFile("qbtapi-fuzz")
	f.Add(data)
	fileTree := "9:file treed8:file.bind0:d6:lengthi5e11:pieces root32:0123456789abcdef0123456789abcdefeee"
	for _, info := range []string{
		"d6:lengthi1e4:name1:a12:piece lengthi16384e6:pieces20:ABCDEFGHIJKLMNOPQRSTe",
		"d5:filesld6:lengthi1e4:pathl1:aeee4:name1:de",
		"d" + fileTree + "12:meta versioni2e4:name8:file.bine",
		"d" + fileTree + "6:lengthi5e12:meta versioni2e4:name8:file.bine",
		"d12:meta versioni3ee",
		"d12:meta version1:2e",
	} {
		f.Add([]byte("d8:announce3:url4:info" + info + "e"))
		f.Add([]byte("d4:info" + info + "8:url-listle" + "e\n"))
	}
	f.Add([]byte("d4:infod1:a" + strings.Repeat("l", 99) + strings.Repeat("e", 99) + "ee"))
	f.Add([]byte("d4:infodee"))
	f.Add([]byte("d4:infoi1ee"))
	f.Fuzz(func(t *testing.T, data []byte) {
		hashes, err := TorrentFileInfoHashes(data)
		if err == nil {
			if (hashes.V1 == "" && hashes.V2 == "") || (hashes.V1 != "" && !isHexString(hashes.V1, infoHashV1HexLength)) ||
				(hashes.V2 != "" && !isHexString(hashes.V2, infoHashV2HexLength)) || hashes.V1 != strings.ToLower(hashes.V1) ||
				hashes.V2 != strings.ToLower(hashes.V2) {
				t.Fatalf("TorrentFileInfoHashes(%q) = %+v: not lower case hex info hashes", data, hashes)
			}
		}
		if reference, ok := referenceInfoHashes(data); ok && (err != nil || hashes != reference) {
			t.Fatalf("TorrentFileInfoHashes(%q) = %+v, %v; the reference gives %+v", data, hashes, err, reference)
		}
	})
}

func FuzzParseVersion(f *testing.F) {
	for _, seed := range []string{"v5.3.1", "5.3.1", " v5.0.0\n", "2.11.4", "2.12", "2", "V5.1.0beta1", "5.2.4.1", "5.2.4.0",
		"05.02.04", "v5.0.3.10-ee", "", "v", "x5.3", "5.", "5..3", ".5", "5.3.1.2.1", "5.3.x", "5.3be\nta", "99999999999999999999",
		"5.0.0 beta", "5.0.0 ", "5.0.0é", "5.1.0rc1.2"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		parsed, err := ParseVersion(raw)
		if err != nil {
			// an invalid version: equal to every other invalid one, older than every valid one, without numbers
			if Version(raw).Compare("") != 0 || Version(raw).Compare("0.0.0") != -1 || Version(raw).Major() != 0 {
				t.Fatalf("invalid version %q: compares %d to an invalid one, %d to 0.0.0, major %d", raw, Version(raw).Compare(""),
					Version(raw).Compare("0.0.0"), Version(raw).Major())
			}
			return
		}
		// canonical: parsing it again gives it back, and it is the same version as the raw one
		again, err := ParseVersion(string(parsed))
		if err != nil || again != parsed {
			t.Fatalf("ParseVersion(%q) = %q, parsing it again gives %q, %v", raw, parsed, again, err)
		}
		if order := Version(raw).Compare(parsed); order != 0 {
			t.Fatalf("Version(%q).Compare(%q) = %d, want 0", raw, parsed, order)
		}
		if parsed.Major() != Version(raw).Major() || parsed.Minor() != Version(raw).Minor() || parsed.Patch() != Version(raw).Patch() {
			t.Fatalf("numbers of %q (%d.%d.%d) differ from the ones of %q", parsed, parsed.Major(), parsed.Minor(), parsed.Patch(), raw)
		}
		if !strings.HasPrefix(string(parsed), strconv.Itoa(parsed.Major())+".") || parsed.Compare(Version("v"+string(parsed))) != 0 {
			t.Fatalf("canonical version %q does not start with its major %d", parsed, parsed.Major())
		}
	})
}

func FuzzVersionCompare(f *testing.F) {
	for _, seed := range [][3]string{{"5.0.0", "5.0.1", "5.1"}, {"2.9", "2.11", "2.11.0"}, {"5.1.0beta1", "5.1.0", "5.1.0rc1"},
		{"", "v", "5"}, {"5.0.0.1", "5.0.0", "5.0.0.0"}, {"5.0.0 x", "5.0.0x", "5.0.0"}} {
		f.Add(seed[0], seed[1], seed[2])
	}
	f.Fuzz(func(t *testing.T, a, b, c string) {
		va, vb, vc := Version(a), Version(b), Version(c)
		ab, ba := va.Compare(vb), vb.Compare(va)
		if ab != -ba || ab < -1 || ab > 1 || va.Compare(va) != 0 {
			t.Fatalf("Compare(%q, %q) = %d, Compare(%q, %q) = %d, Compare(%q, %q) = %d", a, b, ab, b, a, ba, a, a, va.Compare(va))
		}
		if va.AtLeast(vb) != (ab >= 0) {
			t.Fatalf("%q.AtLeast(%q) = %v, Compare = %d", a, b, va.AtLeast(vb), ab)
		}
		if bc, ac := vb.Compare(vc), va.Compare(vc); ab <= 0 && bc <= 0 && ac > 0 {
			t.Fatalf("not transitive: %q <= %q <= %q but Compare(%q, %q) = %d", a, b, c, a, c, ac)
		}
		// the canonical forms compare as the raw versions
		if pa, errA := ParseVersion(a); errA == nil {
			if pb, errB := ParseVersion(b); errB == nil && pa.Compare(pb) != ab {
				t.Fatalf("Compare(%q, %q) = %d, Compare(%q, %q) = %d", a, b, ab, pa, pb, pa.Compare(pb))
			}
		}
	})
}

func FuzzParseWireFloat(f *testing.F) {
	for _, seed := range []string{"0", "12.34", "1,00", "1.234,56", "1,234.56", "1 234,56", "12'345.67", "1 234,56", "-", "",
		"1e5", "1.5", "1,234", "1.2.3", "٣٫٤", "99999999999999999999999999999999999999999999999999999999999999999999999999999999999.99"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, value string) {
		number, err := parseWireFloat(value)
		if err != nil {
			if number != nil {
				t.Fatalf("parseWireFloat(%q) = %v with the error %v", value, *number, err)
			}
			return
		}
		if number == nil || math.IsNaN(*number) || math.IsInf(*number, 0) || *number < 0 {
			t.Fatalf("parseWireFloat(%q) = %v", value, number)
		}
		// formatted back as the server would (2 decimals), it parses to the same number, rounded
		formatted := formatOptionalWireFloat(number)
		if again, err := parseWireFloat(*formatted); err != nil || math.Abs(*again-*number) > 0.005*(1+*number*1e-15) {
			t.Fatalf("parseWireFloat(%q) = %v, formatted %q parses to %v, %v", value, *number, *formatted, again, err)
		}
	})
}

func FuzzParseWireFloatLocales(f *testing.F) {
	for _, seed := range []uint64{0, 1, 99, 100, 123456, 100000000, 999999999999, math.MaxUint32} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, cents uint64) {
		cents %= 1e15 // within the exact range of float64
		units, decimals := strconv.FormatUint(cents/100, 10), fmt.Sprintf("%02d", cents%100)
		want, _ := strconv.ParseFloat(units+"."+decimals, 64)
		// group returns the units with a separator every 3 digits
		group := func(separator string) string {
			var groups []string
			for end := len(units); end > 0; end -= 3 {
				groups = append([]string{units[max(end-3, 0):end]}, groups...)
			}
			return strings.Join(groups, separator)
		}
		// the formats of the locales the server may use (Utils::String::fromDouble, 2 decimals)
		for _, formatted := range []string{units + "." + decimals, units + "," + decimals, group(",") + "." + decimals,
			group(".") + "," + decimals, group(" ") + "," + decimals, group(" ") + "," + decimals, group(" ") + "," + decimals,
			group("'") + "." + decimals, group("’") + "." + decimals} {
			if number, err := parseWireFloat(formatted); err != nil || *number != want {
				t.Fatalf("parseWireFloat(%q) = %v, %v; want %v", formatted, number, err, want)
			}
		}
	})
}

func FuzzMagnetURIInfoHashes(f *testing.F) {
	for _, seed := range []string{"magnet:?xt=urn:btih:dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c",
		"magnet:?xt=urn:btih:3WBFL3G4PSSV7MF37AJSHWDQMLNR63I4&dn=x",
		"magnet:?xt=urn:btmh:122090d4589ab160e37d52db799333641bb4d7dfd9903bed53e16b15740d3ec16ff3",
		"MAGNET:?XT=urn:btih:DD8255ECDC7CA55FB0BBF81323D87062DB1F6D1C&xt=urn:btmh:1220" + strings.Repeat("A", 64),
		"magnet:?xt=urn:btih:" + strings.Repeat("0", 40) + "&xt=urn:btih:" + strings.Repeat("1", 40), "magnet:?dn=no-hash",
		"magnet:?xt=urn:btih:%zz", "http://example.com/a.torrent", "magnet:", ":", "magnet:?xt=urn:btih:" + strings.Repeat("a", 32)} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		magnet, err := url.Parse(raw)
		if err != nil {
			return
		}
		hashes, err := MagnetURIInfoHashes(magnet)
		if err != nil {
			return
		}
		if (hashes.V1 == "" && hashes.V2 == "") || (hashes.V1 != "" && (!isHexString(hashes.V1, infoHashV1HexLength) || hashes.V1 != strings.ToLower(hashes.V1))) ||
			(hashes.V2 != "" && (!isHexString(hashes.V2, infoHashV2HexLength) || hashes.V2 != strings.ToLower(hashes.V2))) {
			t.Fatalf("MagnetURIInfoHashes(%q) = %+v: not lower case hex info hashes", raw, hashes)
		}
		// the magnet URI built from the hashes holds the same hashes
		for _, hash := range []string{hashes.V1, hashes.V2} {
			if hash == "" {
				continue
			}
			built, err := MagnetURIFromInfoHash(hash)
			if err != nil {
				t.Fatalf("MagnetURIFromInfoHash(%q): %v", hash, err)
			}
			if again, err := MagnetURIInfoHashes(built); err != nil || (again.V1 != hash && again.V2 != hash) {
				t.Fatalf("MagnetURIInfoHashes(%s) = %+v, %v; want %s", built, again, err, hash)
			}
		}
	})
}

func FuzzMagnetURIFromInfoHash(f *testing.F) {
	f.Add([]byte(strings.Repeat("\x00", 32)), false)
	f.Add([]byte("0123456789abcdefghij0123456789ab"), true)
	f.Fuzz(func(t *testing.T, raw []byte, upper bool) {
		if len(raw) < 32 {
			return
		}
		v1, v2 := hex.EncodeToString(raw[:20]), hex.EncodeToString(raw[:32])
		for hash, want := range map[string]InfoHashes{v1: {V1: v1}, v2: {V2: v2}, base32.StdEncoding.EncodeToString(raw[:20]): {V1: v1}} {
			if upper {
				hash = strings.ToUpper(hash)
			} else {
				hash = strings.ToLower(hash)
			}
			magnet, err := MagnetURIFromInfoHash(hash)
			if err != nil {
				t.Fatalf("MagnetURIFromInfoHash(%q): %v", hash, err)
			}
			parsed, err := url.Parse(magnet.String())
			if err != nil {
				t.Fatalf("the magnet URI %s does not parse: %v", magnet, err)
			}
			if hashes, err := MagnetURIInfoHashes(parsed); err != nil || hashes != want {
				t.Fatalf("MagnetURIInfoHashes(%s) = %+v, %v; want %+v", magnet, hashes, err, want)
			}
		}
		hybrid, _ := url.Parse("magnet:?xt=urn:btih:" + v1 + "&xt=urn:btmh:1220" + v2)
		if hashes, err := MagnetURIInfoHashes(hybrid); err != nil || hashes != (InfoHashes{V1: v1, V2: v2}) {
			t.Fatalf("MagnetURIInfoHashes(%s) = %+v, %v", hybrid, hashes, err)
		}
	})
}
