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

// libtorrentRefusesBencoding reports whether libtorrent refuses a .torrent file for its bencoding (libtorrent 2.1
// src/bdecode.cpp, and torrent_info, which then requires an "info" dictionary): a root that is not a dictionary,
// an error up to the end of the root (a dictionary key that is not a string, an integer without digits or without
// its "e", a string longer than the data, a truncated list or dictionary, values nested far deeper than the limit
// of 100 levels), or no "info" dictionary (the first "info" key). As libtorrent: the keys in any order, leading
// zeros accepted, what follows the root ignored. The content of the info dictionary is not looked at.
func libtorrentRefusesBencoding(data []byte) bool {
	var parse func(start, depth int) (end int, ok bool)
	parse = func(start, depth int) (end int, ok bool) {
		isDigit := func(offset int) bool { return offset < len(data) && data[offset] >= '0' && data[offset] <= '9' }
		if start >= len(data) || depth > 101 { // beyond any off-by-one of the depth limit
			return
		}
		switch kind := data[start]; {
		case kind == 'i': // check_integer: an optional "-", then at least a digit
			end = start + 1
			if end < len(data) && data[end] == '-' {
				end++
			}
			digits := end
			for isDigit(end) {
				end++
			}
			return end + 1, end > digits && end < len(data) && data[end] == 'e'
		case isDigit(start):
			colon := start
			for isDigit(colon) {
				colon++
			}
			length, err := strconv.ParseInt(string(data[start:colon]), 10, 64)
			if colon >= len(data) || data[colon] != ':' || err != nil || length > int64(len(data)-colon-1) {
				return
			}
			return colon + 1 + int(length), true
		case kind == 'l' || kind == 'd':
			for end = start + 1; end < len(data); {
				if data[end] == 'e' {
					return end + 1, true
				}
				if kind == 'd' && !isDigit(end) { // bdecode: expected_digit, a key is a string
					return end, false
				}
				if end, ok = parse(end, depth+1); !ok {
					return
				}
				if kind == 'd' {
					if end, ok = parse(end, depth+1); !ok {
						return
					}
				}
			}
		}
		return end, false
	}
	if len(data) == 0 || data[0] != 'd' {
		return true
	}
	if _, ok := parse(0, 0); !ok {
		return true
	}
	// the first "info" key of the root, a dictionary
	for offset := 1; data[offset] != 'e'; {
		keyEnd, _ := parse(offset, 1)
		valueEnd, _ := parse(keyEnd, 1)
		if _, key, _ := strings.Cut(string(data[offset:keyEnd]), ":"); key == "info" { // the length may have leading zeros
			return data[keyEnd] != 'd'
		}
		offset = valueEnd
	}
	return true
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
	// what libtorrent refuses: non string keys (in the root, in a nested dictionary), integers without digits, a
	// root that is not a dictionary, a second "info" key after one that is not a dictionary; and what it accepts:
	// unsorted keys, leading zeros, data after the root
	for _, raw := range []string{"di1ei2ee", "di1ei2e4:infodee", "d4:infod1:ai1ei2ei3eee", "d4:infod1:ad1:bi1ei2ei3eeee", "d4:infod1:ali-eeee", "d4:infod1:ai-0eee", "l4:infodee",
		"d4:info3:abc4:infodee", "d4:infod1:bi1e1:ai2ee1:xi007ee", "d4:infodee trailing", "d04:infodee", "d4:infod1:al" + strings.Repeat("d1:ai1e", 3) + "e"} {
		f.Add([]byte(raw))
	}
	// E10 (round 8): a negative integer, an integer not ended by "e", truncated dictionaries
	for _, raw := range []string{"d4:infod1:ai-5eee", "d4:infod1:ai12x1:bi1eee", "d4:infod1:ai1e", "d4:infod1:a1:b", "d4:infod1:ai1ee"} {
		f.Add([]byte(raw))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		hashes, err := TorrentFileInfoHashes(data)
		// E13: what libtorrent refuses for its bencoding is refused
		if err == nil && libtorrentRefusesBencoding(data) {
			t.Fatalf("TorrentFileInfoHashes(%q) = %+v, but libtorrent refuses its bencoding", data, hashes)
		}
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

// referenceMagnetInfoHashes reads the info hashes of the text of a magnet URI as libtorrent 2.1 does
// (magnet_uri.cpp parse_magnet_uri, string_util.cpp split_string, escape_string.cpp unescape_string and
// base32decode): ok is false when libtorrent refuses the URI (or finds no info hash). conflict reports two
// different hashes of the same version, libtorrent keeping the last one where MagnetURIInfoHashes refuses them.
func referenceMagnetInfoHashes(magnet string) (hashes InfoHashes, ok, conflict bool) {
	rest, isMagnet := strings.CutPrefix(magnet, "magnet:?")
	if !isMagnet {
		return
	}
	split := func(s string, separator string) (before, after string) { // split_string: the first separator
		before, after, _ = strings.Cut(s, separator)
		return
	}
	set := func(hash *string, value []byte) {
		encoded := hex.EncodeToString(value)
		conflict = conflict || (*hash != "" && *hash != encoded)
		*hash = encoded
	}
	for rest != "" {
		var name, value string
		name, rest = split(rest, "=")
		value, rest = split(rest, "&")
		if stripped, number := split(name, "."); strings.Trim(number, "0123456789") == "" {
			name = stripped
		}
		if len(name) != 2 || (name[0]|0x20) != 'x' || (name[1]|0x20) != 't' {
			continue
		}
		if strings.Contains(value, "%") {
			var unescaped []byte
			for index := 0; index < len(value); index++ { // unescape_string: "+" is a space, %XX a byte
				switch value[index] {
				case '+':
					unescaped = append(unescaped, ' ')
				case '%':
					decoded, err := hex.DecodeString(value[min(index+1, len(value)):min(index+3, len(value))])
					if err != nil || len(decoded) != 1 {
						return InfoHashes{}, false, false
					}
					unescaped = append(unescaped, decoded[0])
					index += 2
				default:
					unescaped = append(unescaped, value[index])
				}
			}
			value = string(unescaped)
		}
		if v1, found := strings.CutPrefix(value, "urn:btih:"); found {
			var decoded []byte
			var err error
			switch len(v1) {
			case 40:
				decoded, err = hex.DecodeString(v1)
			case 32: // base32decode by blocks of 8: "1" is "I", a "=" first in a block reads as "A", anywhere else
				// it cuts the block, which then decodes to less than its 5 bytes
				blocks := []byte(strings.ToUpper(strings.Map(func(r rune) rune {
					if r >= 'a' && r <= 'z' {
						return r - 'a' + 'A'
					}
					return r
				}, v1)))
				for index, char := range blocks {
					switch {
					case char == '1':
						blocks[index] = 'I'
					case char == '=' && index%8 == 0 && !strings.Contains(string(blocks[index+1:index+8]), "="):
						blocks[index] = 'A'
					}
				}
				decoded, err = base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(string(blocks))
			default:
				return InfoHashes{}, false, false
			}
			if err != nil || len(decoded) != 20 {
				return InfoHashes{}, false, false
			}
			set(&hashes.V1, decoded)
		} else if multihash, found := strings.CutPrefix(value, "urn:btmh:"); found {
			v2, isSHA256 := strings.CutPrefix(multihash, "1220")
			decoded, err := hex.DecodeString(v2)
			if !isSHA256 || len(v2) != 64 || err != nil {
				return InfoHashes{}, false, false
			}
			set(&hashes.V2, decoded)
		}
	}
	ok = hashes.V1 != "" || hashes.V2 != ""
	return
}

func FuzzMagnetURIInfoHashes(f *testing.F) {
	for _, seed := range []string{"magnet:?xt=urn:btih:dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c",
		"magnet:?xt=urn:btih:3WBFL3G4PSSV7MF37AJSHWDQMLNR63I4&dn=x",
		"magnet:?xt=urn:btmh:122090d4589ab160e37d52db799333641bb4d7dfd9903bed53e16b15740d3ec16ff3",
		"MAGNET:?XT=urn:btih:DD8255ECDC7CA55FB0BBF81323D87062DB1F6D1C&xt=urn:btmh:1220" + strings.Repeat("A", 64),
		"magnet:?xt=urn:btih:" + strings.Repeat("0", 40) + "&xt=urn:btih:" + strings.Repeat("1", 40), "magnet:?dn=no-hash",
		"magnet:?xt=urn:btih:%zz", "http://example.com/a.torrent", "magnet:", ":", "magnet:?xt=urn:btih:" + strings.Repeat("a", 32),
		// the forms of libtorrent: numbered and upper case names, escaped values, base32 quirks, other multihashes
		"magnet:?xt.1=urn:btih:dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c&xt.2=urn:btmh:1220" + strings.Repeat("b", 64),
		"magnet:?xt.=urn%3Abtih%3Add8255ecdc7ca55fb0bbf81323d87062db1f6d1c", "magnet:?xt.1.2=urn:btih:dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c",
		"magnet:?xt=urn:btih:3WBFL3G4PSSV7MF37AJSHWDQMLNR6314", "magnet:?xt=urn:btih:=WBFL3G4PSSV7MF37AJSHWDQ=LNR63I4",
		"magnet:?xt=urn:btih:3WBFL3G4PSSV7MF37AJSHWDQMLNR63I=", "magnet:?xt=urn:btmh:1114" + strings.Repeat("c", 64),
		"magnet:?a&xt=urn:btih:dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c", "magnet:?xt=urn:btih:dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c#f",
		"magnet:?xt=urn:btih:dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c&xt=urn:btih:%"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		magnet, err := url.Parse(raw)
		if err != nil {
			return
		}
		hashes, err := MagnetURIInfoHashes(magnet)
		// B3: the hashes libtorrent reads from the text the server receives
		switch reference, ok, conflict := referenceMagnetInfoHashes(magnet.String()); {
		case !ok && err == nil:
			t.Fatalf("MagnetURIInfoHashes(%q) = %+v, but libtorrent refuses %q", raw, hashes, magnet.String())
		case ok && conflict && err == nil:
			t.Fatalf("MagnetURIInfoHashes(%q) = %+v, expected an error for two different hashes of the same version", raw, hashes)
		case ok && !conflict && (err != nil || hashes != reference):
			t.Fatalf("MagnetURIInfoHashes(%q) = %+v, %v; libtorrent reads %+v from %q", raw, hashes, err, reference, magnet.String())
		}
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
