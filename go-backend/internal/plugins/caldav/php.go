package caldav

// The small PHP helpers the ported plugin code needs. Keeping them here makes it
// obvious which quirks are reproduced on purpose.

import (
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// phpString is PHP's (string) cast for the values a decoded JSON document, an
// account model or a plugin setting holds.
func phpString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case bool:
		if typed {
			return "1"
		}
		return ""
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	}
	return ""
}

// phpEmpty ports PHP's empty() for the values the plugin sees.
func phpEmpty(value any) bool {
	switch typed := value.(type) {
	case nil:
		return true
	case string:
		return "" == typed || "0" == typed
	case bool:
		return !typed
	case int:
		return 0 == typed
	case int64:
		return 0 == typed
	case float64:
		return 0 == typed
	case []any:
		return 0 == len(typed)
	case map[string]any:
		return 0 == len(typed)
	}
	return false
}

// md5Hex is PHP's md5().
func md5Hex(value string) string {
	sum := md5.Sum([]byte(value))
	return hex.EncodeToString(sum[:])
}

// jsonQuote is json_encode() of a single string with PHP's default flags: the
// escaping of "/" as "\/" and of every non-ASCII rune as \uXXXX (with surrogate
// pairs above the BMP) are what make the "calendar_sync" document byte identical
// to the one the PHP backend writes.
func jsonQuote(value string) string {
	var builder strings.Builder

	builder.WriteByte('"')
	for index := 0; index < len(value); {
		character := value[index]

		// The escaped ASCII characters first, so a multi byte sequence never
		// has to be inspected byte by byte.
		switch character {
		case '"':
			builder.WriteString(`\"`)
			index++
			continue
		case '\\':
			builder.WriteString(`\\`)
			index++
			continue
		case '/':
			builder.WriteString(`\/`)
			index++
			continue
		case '\b':
			builder.WriteString(`\b`)
			index++
			continue
		case '\f':
			builder.WriteString(`\f`)
			index++
			continue
		case '\n':
			builder.WriteString(`\n`)
			index++
			continue
		case '\r':
			builder.WriteString(`\r`)
			index++
			continue
		case '\t':
			builder.WriteString(`\t`)
			index++
			continue
		}

		if 0x20 > character {
			builder.WriteString(uEscape(uint16(character)))
			index++
			continue
		}

		r, size := utf8.DecodeRuneInString(value[index:])
		if utf8.RuneError == r && 1 == size {
			// Invalid UTF-8: PHP's json_encode() fails; the replacement
			// character keeps the document parseable instead.
			builder.WriteRune(utf8.RuneError)
			index++
			continue
		}
		index += size

		if 0x80 <= r {
			// json_encode() escapes every non-ASCII rune (0x7F stays as it is);
			// utf16.Encode produces the surrogate pair above the BMP.
			for _, unit := range utf16.Encode([]rune{r}) {
				builder.WriteString(uEscape(unit))
			}
			continue
		}

		builder.WriteRune(r)
	}
	builder.WriteByte('"')

	return builder.String()
}

// uEscape is the \uXXXX sequence of one UTF-16 code unit.
func uEscape(unit uint16) string {
	const digits = "0123456789abcdef"

	return string([]byte{
		'\\', 'u',
		digits[(unit>>12)&0xF],
		digits[(unit>>8)&0xF],
		digits[(unit>>4)&0xF],
		digits[unit&0xF],
	})
}

// randomSuffix is substr(md5(uniqid('', true)), 0, 8): the fallback a
// non-alphanumeric calendar name gets (and the last resort of
// uniqueCalendarId()).
func randomSuffix() string {
	var buffer [16]byte
	if _, err := rand.Read(buffer[:]); nil != err {
		return "00000000"
	}
	return md5Hex(hex.EncodeToString(buffer[:]))[:8]
}

// phpStrtok is PHP's strtok($sText, $sDelimiters) for a single call: the text up
// to the first delimiter, or the whole text when it holds none. The ported code
// only ever uses it to cut the property name off a parameter list
// ("DTSTART;TZID=…" → "DTSTART").
func phpStrtok(text, delimiters string) string {
	if index := strings.IndexAny(text, delimiters); 0 <= index {
		return text[:index]
	}
	return text
}

// phpTrim is PHP's trim($sText) with the default charlist. It is not
// strings.TrimSpace: PHP does not trim the Unicode whitespace (a non-breaking
// space survives, for instance).
func phpTrim(text string) string { return strings.Trim(text, phpTrimCutset) }

// hasPrefixFold is the "0 === stripos($sText, $sPrefix)" test.
func hasPrefixFold(text, prefix string) bool {
	return len(prefix) <= len(text) && strings.EqualFold(text[:len(prefix)], prefix)
}

// containsFold is the "false !== stripos($sText, $sNeedle)" test.
func containsFold(text, needle string) bool {
	return strings.Contains(strings.ToLower(text), strings.ToLower(needle))
}

// trimmedLine is rtrim($sLine) with PHP's default charlist, applied to the lines
// of an unfolded iCalendar text.
func trimmedLine(line string) string { return strings.TrimRight(line, phpTrimCutset) }

// phpUniqid is PHP's uniqid($sPrefix): the prefix plus the current seconds (8
// hex digits) and microseconds (5 hex digits), i.e. the 13 hex characters of
// "event-63f1a2b4c5d6e7". The shape is part of the stored resources (the UID of
// a created event), so it is reproduced rather than replaced by a UUID.
func phpUniqid(prefix string) string {
	now := time.Now()
	return fmt.Sprintf("%s%08x%05x", prefix, now.Unix(), now.Nanosecond()/1000)
}

// phpUniqidEntropy is PHP's uniqid($sPrefix, true): the more_entropy form of
// phpUniqid() with a "." and eight extra decimal digits appended. PHP derives
// those digits from its LCG; the value is opaque to every consumer (it only has
// to be unique), so Go uses random bytes instead.
func phpUniqidEntropy(prefix string) string {
	var buffer [4]byte
	digits := "00000000"
	if _, err := rand.Read(buffer[:]); nil == err {
		digits = fmt.Sprintf("%08d", binary.BigEndian.Uint32(buffer[:])%100000000)
	}
	return phpUniqid(prefix) + "." + digits
}

// phpInt is PHP's (int) cast for the values a decoded JSON document, an account
// model or a plugin setting holds.
func phpInt(value any) int {
	switch typed := value.(type) {
	case nil:
		return 0
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case bool:
		if typed {
			return 1
		}
		return 0
	case string:
		return leadingIntValue(typed)
	}
	return 0
}

// leadingIntValue is PHP's intval() for a string: the leading decimal number.
func leadingIntValue(value string) int {
	value = strings.TrimSpace(value)

	end := 0
	if 0 < len(value) && ('+' == value[0] || '-' == value[0]) {
		end = 1
	}
	start := end
	for end < len(value) && '0' <= value[end] && '9' >= value[end] {
		end++
	}
	if end == start {
		return 0
	}

	number, err := strconv.Atoi(value[:end])
	if nil != err {
		return 0
	}
	return number
}

// sha1Rand is MailSo\Base\Utils::Sha1Rand(): sha1($sAdditionalSalt . random_bytes(16)).
func sha1Rand(additionalSalt string) string {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); nil != err {
		return md5Hex(additionalSalt)
	}
	sum := sha1.Sum(append([]byte(additionalSalt), buffer...))
	return hex.EncodeToString(sum[:])
}
