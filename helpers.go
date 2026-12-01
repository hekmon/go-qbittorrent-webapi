package qbtapi

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/hekmon/cunits/v3"
)

// String returns a pointer to the string value passed in.
// Useful for the many *string fields in the API model.
func String(value string) *string {
	return &value
}

// Int returns a pointer to the int value passed in.
// Useful for the many *int fields in the API model.
func Int(value int) *int {
	return &value
}

// Bool returns a pointer to the bool value passed in.
// Useful for the many *bool fields in the API model.
func Bool(value bool) *bool {
	return &value
}

// Int64 returns a pointer to the int64 value passed in.
// Useful for the *int64 fields in the API model (e.g. byte sizes of the preferences).
func Int64(value int64) *int64 {
	return &value
}

// Float64 returns a pointer to the float64 value passed in.
// Useful for the *float64 fields in the API model (e.g. ratio limits).
func Float64(value float64) *float64 {
	return &value
}

// Duration returns a pointer to the time.Duration value passed in.
// Useful for the *time.Duration fields in the API model (e.g. seeding time limits).
func Duration(value time.Duration) *time.Duration {
	return &value
}

// Bits returns a pointer to the cunits.Bits value passed in.
// Useful for the *cunits.Bits fields in the API model (e.g. TorrentCreatorTaskOptions.PieceSize).
func Bits(value cunits.Bits) *cunits.Bits {
	return &value
}

// checkInt32Parameter refuses a parameter value the server reads as a 32 bits int (QString::toInt,
// Utils::String::parseInt): out of that range the conversion fails and the server silently reads 0 or its
// default instead (e.g. 0, "every job", for a search job ID).
func checkInt32Parameter(name string, value int64) (err error) {
	if value < math.MinInt32 || value > math.MaxInt32 {
		err = fmt.Errorf("%s %d is out of the range the server reads (a 32 bits integer: %d to %d)", name, value, math.MinInt32, math.MaxInt32)
	}
	return
}

// isASCIIControl reports whether r is an ASCII control character (a line break, a tab, NUL, DEL, ...).
func isASCIIControl(r rune) bool {
	return r < ' ' || r == 0x7f
}

/*
	Printing values holding a secret
*/

// redactedValue replaces a non empty secret when a value holding one is printed.
const redactedValue = "[redacted]"

// redactSecret returns redactedValue for a non empty secret, the empty string as is.
func redactSecret(secret string) string {
	if secret == "" {
		return ""
	}
	return redactedValue
}

// formatRedacted implements fmt.Formatter for the types holding a secret: %#v prints goText (their GoString)
// and every other verb prints text (their String, without the secrets) with the verb and its flags (%q quotes
// it, %x hex-encodes it, %d reports a bad verb), so that no verb reaches the secrets by reflection.
func formatRedacted(state fmt.State, verb rune, text, goText string) {
	if verb == 'v' && state.Flag('#') {
		_, _ = io.WriteString(state, goText)
		return
	}
	_, _ = fmt.Fprintf(state, fmt.FormatString(state, verb), text)
}

// unlimitedSpeedBits is the value of the Speed meaning "no limit" (see UnlimitedSpeedLimit).
const unlimitedSpeedBits = cunits.Bits(math.MaxUint64)

// maxSpeedLimitBytes is the highest speed limit (bytes/s) the server can store: every limit is a 32 bits int there.
const maxSpeedLimitBytes = math.MaxInt32

// UnlimitedSpeedLimit returns the Speed meaning "no limit": the decoded limits use it for the server "no limit"
// values (0 or -1) and the methods setting a limit send it as the server "no limit" value. Test a Speed with
// Speed.IsUnlimited.
func UnlimitedSpeedLimit() Speed {
	return Speed{cunits.Speed{Bits: unlimitedSpeedBits}}
}

// Speed is a transfer rate or a speed limit. It wraps cunits.Speed (use its methods for the unit conversions)
// and represents "no limit" with UnlimitedSpeedLimit(), printed as "unlimited". String prints the other
// speeds in bits per second with a decimal prefix (e.g. "1.64 Mb/s"), as cunits does.
//
// As a limit, a zero Speed also means "no limit": the server reads a 0 limit as no limit, so the methods
// setting a limit send a zero Speed as no limit, and the limits read back report UnlimitedSpeedLimit().
//
// Only the methods of Speed (IsUnlimited, ToBytes, String) know UnlimitedSpeedLimit(): it is the largest
// cunits.Bits value (math.MaxUint64 bits per second), which the methods of the embedded cunits.Speed (Bytes,
// GetHumanSizeRepresentation, ...) and any arithmetic on its bits treat as a huge speed. Check IsUnlimited
// first.
type Speed struct {
	cunits.Speed // Speed value (bits per second, see cunits for the conversions)
}

// IsUnlimited reports whether the speed is UnlimitedSpeedLimit() ("no limit").
func (s Speed) IsUnlimited() bool {
	return s.Bits == unlimitedSpeedBits
}

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model (e.g.
// AddNewTorrentsOptions.UploadSpeedLimit).
func (s Speed) Ptr() *Speed {
	return &s
}

// ToBytes returns the speed in bytes per second (truncated), or -1 for UnlimitedSpeedLimit().
func (s Speed) ToBytes() int64 {
	if s.IsUnlimited() {
		return -1
	}
	return int64(s.Bytes())
}

// String returns the speed in a human readable form, or "unlimited" for UnlimitedSpeedLimit().
func (s Speed) String() string {
	if s.IsUnlimited() {
		return "unlimited"
	}
	return s.Speed.String()
}

// SpeedFromBytes returns the Speed of a number of bytes per second, the reverse of Speed.ToBytes: -1 (or any
// negative value, the server "no limit" sentinel) gives UnlimitedSpeedLimit(), 0 gives a zero Speed (a zero rate;
// as a limit, it also means "no limit", see Speed).
func SpeedFromBytes(bytes int64) Speed {
	if bytes < 0 {
		return UnlimitedSpeedLimit()
	}
	return Speed{cunits.Speed{Bits: cunits.ImportInBytes(float64(bytes))}}
}

// unknownEnumString is the String() of a numeric enum value that has no known meaning, the same for every
// numeric enum (e.g. "Unknown (7)").
func unknownEnumString(value int64) string {
	return fmt.Sprintf("Unknown (%d)", value)
}

/*
	Wire format helpers (private): sentinel values sent by the server are normalized here so that
	every domain decodes them the same way.
*/

// speedFromRate converts a transfer rate (bytes/s) sent by the server. A rate is never a limit:
// negative values (e.g. -1 for an average speed that cannot be computed yet) decode to 0.
func speedFromRate(bytesPerSecond int64) Speed {
	if bytesPerSecond < 0 {
		bytesPerSecond = 0
	}
	return Speed{cunits.Speed{Bits: cunits.ImportInBytes(float64(bytesPerSecond))}}
}

// speedToRate is the reverse of speedFromRate.
func speedToRate(speed Speed) int64 {
	if speed.IsUnlimited() {
		return 0
	}
	return int64(speed.Bytes())
}

// speedFromLimit converts a speed limit (bytes/s) sent by the server: 0 (torrent list, limits getters)
// and -1 (torrent properties) both mean "no limit" and decode to UnlimitedSpeedLimit().
func speedFromLimit(bytesPerSecond int64) Speed {
	if bytesPerSecond <= 0 {
		return UnlimitedSpeedLimit()
	}
	return Speed{cunits.Speed{Bits: cunits.ImportInBytes(float64(bytesPerSecond))}}
}

// speedToLimit is the reverse of speedFromLimit: "no limit" (UnlimitedSpeedLimit or a speed below 1 byte/s) is
// encoded as unlimitedWireValue (0 in the torrent list, -1 in the torrent properties, matching what the server
// sends).
func speedToLimit(speed Speed, unlimitedWireValue int64) int64 {
	bytesPerSecond := int64(speed.Bytes())
	if speed.IsUnlimited() || bytesPerSecond <= 0 {
		return unlimitedWireValue
	}
	return bytesPerSecond
}

// speedLimitUnlimitedParameter is the "no limit" value every setter sends: -1 is understood by every endpoint
// of every v5 server (torrents/setDownloadLimit and transfer/setDownloadLimit turn 0 into -1 then store any
// negative value as no limit, transfer/setSpeedLimits stores any value ≤ 0 as no limit, and -1 is the
// "unset" default of torrents/add `upLimit` / `dlLimit` and of the RSS rules torrent parameters).
const speedLimitUnlimitedParameter = -1

// speedLimitParameter encodes a limit for a setter parameter, in bytes/s: speedLimitUnlimitedParameter for no
// limit (UnlimitedSpeedLimit or a zero Speed). The server stores every limit in a 32 bits int: a higher limit
// is refused (the server would silently truncate it).
func speedLimitParameter(limit Speed) (value string, err error) {
	bytesPerSecond := speedToLimit(limit, speedLimitUnlimitedParameter)
	if bytesPerSecond > maxSpeedLimitBytes {
		err = fmt.Errorf("speed limit %v exceeds the highest limit the server can store (%d bytes/s)", limit, maxSpeedLimitBytes)
		return
	}
	value = strconv.FormatInt(bytesPerSecond, 10)
	return
}

// bitsFromBytes converts a size (bytes) sent by the server. Sizes are -1 while the torrent
// metadata is missing: negative values decode to 0.
func bitsFromBytes(bytes int64) cunits.Bits {
	if bytes < 0 {
		bytes = 0
	}
	return cunits.ImportInBytes(float64(bytes))
}

// bitsToBytes is the reverse of bitsFromBytes.
func bitsToBytes(bits cunits.Bits) int64 {
	return int64(bits.Bytes())
}

// timeNeverWireValue is what the server sends for most timestamps that never happened or are unknown
// (completion_on, seen_complete, creation_date, ...). Tracker announce times use 0 instead.
const timeNeverWireValue = -1

// timeFromUnix converts a Unix timestamp (seconds) sent by the server. The server uses -1
// (and 0 for some fields) for "never" or "unknown": these decode to the zero time.Time (use IsZero()).
func timeFromUnix(seconds int64) time.Time {
	if seconds <= 0 {
		return time.Time{}
	}
	return time.Unix(seconds, 0)
}

// timeToUnix is the reverse of timeFromUnix: the zero time.Time is encoded as neverWireValue
// (the value the server itself sends for that field).
func timeToUnix(t time.Time, neverWireValue int64) int64 {
	if t.IsZero() {
		return neverWireValue
	}
	return t.Unix()
}

// durationToMinutes converts a duration to the integer minutes used on the wire by the share limits
// (truncated toward zero, so -1 / -2 minute sentinels are preserved; the setters refuse a limit below a minute,
// which would become 0, a limit reached at once: see validateSeedingTimeLimit).
func durationToMinutes(d time.Duration) int64 {
	return int64(d / time.Minute)
}

// minutesToDuration is the reverse of durationToMinutes.
func minutesToDuration(minutes int64) time.Duration {
	return time.Duration(minutes) * time.Minute
}

/*
	Optional wire format helpers (private): the same conversions for the pointer fields of the partial
	objects (deltas) sent by the sync endpoints. A nil input (key absent) gives a nil output.
*/

func optionalSpeedFromRate(bytesPerSecond *int64) *Speed {
	if bytesPerSecond == nil {
		return nil
	}
	speed := speedFromRate(*bytesPerSecond)
	return &speed
}

func optionalSpeedToRate(speed *Speed) *int64 {
	if speed == nil {
		return nil
	}
	return Int64(speedToRate(*speed))
}

func optionalSpeedFromLimit(bytesPerSecond *int64) *Speed {
	if bytesPerSecond == nil {
		return nil
	}
	speed := speedFromLimit(*bytesPerSecond)
	return &speed
}

func optionalSpeedToLimit(speed *Speed, unlimitedWireValue int64) *int64 {
	if speed == nil {
		return nil
	}
	return Int64(speedToLimit(*speed, unlimitedWireValue))
}

func optionalBitsFromBytes(bytes *int64) *cunits.Bits {
	if bytes == nil {
		return nil
	}
	bits := bitsFromBytes(*bytes)
	return &bits
}

func optionalBitsToBytes(bits *cunits.Bits) *int64 {
	if bits == nil {
		return nil
	}
	return Int64(bitsToBytes(*bits))
}

func optionalTimeFromUnix(seconds *int64) *time.Time {
	if seconds == nil {
		return nil
	}
	t := timeFromUnix(*seconds)
	return &t
}

func optionalTimeToUnix(t *time.Time, neverWireValue int64) *int64 {
	if t == nil {
		return nil
	}
	return Int64(timeToUnix(*t, neverWireValue))
}

// optionalSecondsToDuration converts a duration sent as integer seconds.
func optionalSecondsToDuration(seconds *int64) *time.Duration {
	if seconds == nil {
		return nil
	}
	return Duration(time.Duration(*seconds) * time.Second)
}

func optionalDurationToSeconds(d *time.Duration) *int64 {
	if d == nil {
		return nil
	}
	return Int64(int64(*d / time.Second))
}

func optionalMinutesToDuration(minutes *int64) *time.Duration {
	if minutes == nil {
		return nil
	}
	return Duration(minutesToDuration(*minutes))
}

func optionalDurationToMinutes(d *time.Duration) *int64 {
	if d == nil {
		return nil
	}
	return Int64(durationToMinutes(*d))
}

// wireFloatDecimals is the fixed number of decimals of the numbers the server formats as strings.
const wireFloatDecimals = 2

// wireFloatGroupDigits is the number of digits after the last group separator of a number without decimals.
const wireFloatGroupDigits = 3

// wireFloatGroupSeparators lists the digit group separators of the locales, besides "." and ",": space,
// no-break space (U+00A0), narrow no-break space (U+202F), thin space (U+2009), apostrophe and right
// single quotation mark (U+2019).
const wireFloatGroupSeparators = " \u00a0\u202f\u2009'\u2019"

// parseWireFloat parses a number the server sends as a string (e.g. "12.34" percentages of the server state).
// The server formats it with its system locale (Utils::String::fromDouble, always wireFloatDecimals
// decimals): the decimal mark is "." or "," and the digits may be grouped ("1,00", "1.234,56", "1,234.56",
// "1 234,56", "12'345.67"). The last "." or "," followed by exactly wireFloatDecimals digits is the decimal
// mark, every other one is a group separator; "0" (sent for a zero value) has no decimals. Numbers written
// with non ASCII digits are not supported and return an error.
func parseWireFloat(value string) (number *float64, err error) {
	var digits strings.Builder
	markAt := -1 // number of digits before the last "." or ","
	for _, char := range strings.TrimSpace(value) {
		switch {
		case char >= '0' && char <= '9':
			digits.WriteRune(char)
		case char == '.' || char == ',':
			markAt = digits.Len()
		case strings.ContainsRune(wireFloatGroupSeparators, char):
			// group separator: skipped
		default:
			err = fmt.Errorf("unexpected character %q in %q", char, value)
			return
		}
	}
	raw := digits.String()
	if raw == "" {
		err = fmt.Errorf("no digits in %q", value)
		return
	}
	if markAt != -1 {
		switch len(raw) - markAt {
		case wireFloatDecimals: // decimal mark
			raw = raw[:markAt] + "." + raw[markAt:]
		case wireFloatGroupDigits: // group separator of a number without decimals
		default:
			err = fmt.Errorf("unexpected separator position in %q", value)
			return
		}
	}
	parsed, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		err = fmt.Errorf("parsing %q failed: %w", value, err)
		return
	}
	number = &parsed
	return
}

// parseOptionalWireFloat converts an optional number sent as a string: nil when absent or when it can not
// be parsed (see parseWireFloat), so that an unexpected format never fails the decoding of the whole object.
func parseOptionalWireFloat(value *string) (number *float64) {
	if value == nil {
		return
	}
	number, err := parseWireFloat(*value)
	if err != nil {
		number = nil
	}
	return
}

// formatOptionalWireFloat is the reverse of parseOptionalWireFloat (2 decimals, as the server does, "0" for zero).
func formatOptionalWireFloat(number *float64) *string {
	if number == nil {
		return nil
	}
	if *number == 0 {
		return String("0")
	}
	formatted := strconv.FormatFloat(*number, 'f', 2, 64)
	return &formatted
}

// optionalJSONValue records whether a JSON key was present, even with a null value (a pointer can not
// tell null from absent), and keeps its decoded value.
type optionalJSONValue struct {
	present bool
	value   any
}

func (ojv *optionalJSONValue) UnmarshalJSON(data []byte) (err error) {
	ojv.present = true
	err = json.Unmarshal(data, &ojv.value)
	return
}

// optionalNullableString converts an optional string key of a delta: nil when absent (unchanged), a pointer
// to an empty string when null (cleared), a pointer to the string otherwise.
func optionalNullableString(ojv optionalJSONValue) (value *string, err error) {
	if !ojv.present {
		return
	}
	switch raw := ojv.value.(type) {
	case nil:
		value = String("")
	case string:
		value = String(raw)
	default:
		err = fmt.Errorf("unexpected value %v (%T), expected a string or null", raw, raw)
	}
	return
}
