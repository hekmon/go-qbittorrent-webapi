package qbtapi

import (
	"encoding/json"
	"math"
	"strconv"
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

var (
	// UnlimitedSpeedLimit is the Speed meaning "no limit": the decoded limits use it for the server "no limit"
	// values (0 or -1) and the methods setting a limit send it as the server "no limit" value.
	UnlimitedSpeedLimit = Speed{cunits.Speed{Bits: math.MaxUint64}}
)

// Speed is a transfer rate or a speed limit. It wraps cunits.Speed (use its methods for the unit conversions)
// and represents "no limit" with UnlimitedSpeedLimit, printed as "unlimited".
type Speed struct {
	cunits.Speed // Speed value (bits per second, see cunits for the conversions)
}

// Unlimited reports whether the speed is UnlimitedSpeedLimit ("no limit").
func (s Speed) Unlimited() bool {
	return s == UnlimitedSpeedLimit
}

// ToBytes returns the speed in bytes per second, or -1 for UnlimitedSpeedLimit.
func (s Speed) ToBytes() int {
	if s.Unlimited() {
		return -1
	}
	return int(s.Bytes())
}

// String returns the speed in a human readable form, or "unlimited" for UnlimitedSpeedLimit.
func (s Speed) String() string {
	if s.Unlimited() {
		return "unlimited"
	}
	return s.Speed.String()
}

// GetSpeedFromBytes returns the Speed of a number of bytes per second, -1 giving UnlimitedSpeedLimit
// (the reverse of Speed.ToBytes). 0 gives a zero Speed, not UnlimitedSpeedLimit.
func GetSpeedFromBytes(bytes int) Speed {
	switch bytes {
	case -1:
		return UnlimitedSpeedLimit
	default:
		return Speed{cunits.Speed{Bits: cunits.ImportInBytes(float64(bytes))}}
	}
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
	if speed.Unlimited() {
		return 0
	}
	return int64(speed.Bytes())
}

// speedFromLimit converts a speed limit (bytes/s) sent by the server: 0 (torrent list, limits getters)
// and -1 (torrent properties) both mean "no limit" and decode to UnlimitedSpeedLimit.
func speedFromLimit(bytesPerSecond int64) Speed {
	if bytesPerSecond <= 0 {
		return UnlimitedSpeedLimit
	}
	return Speed{cunits.Speed{Bits: cunits.ImportInBytes(float64(bytesPerSecond))}}
}

// speedToLimit is the reverse of speedFromLimit: "no limit" is encoded as unlimitedWireValue
// (0 in the torrent list, -1 in the torrent properties, matching what the server sends).
func speedToLimit(speed Speed, unlimitedWireValue int64) int64 {
	if speed.Unlimited() || speed.Bytes() == 0 {
		return unlimitedWireValue
	}
	return int64(speed.Bytes())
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
// (truncated toward zero, so -1 / -2 minute sentinels are preserved).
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

// parseWireFloat parses a number the server sends as a string (e.g. "12.34" percentages of the server state).
func parseWireFloat(value string) (number *float64, err error) {
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return
	}
	number = &parsed
	return
}

func parseOptionalWireFloat(value *string) (number *float64, err error) {
	if value == nil {
		return
	}
	number, err = parseWireFloat(*value)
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
