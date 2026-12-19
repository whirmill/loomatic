package lane

// Python's UTF-8 decoding errors, word for word (UnicodeDecodeError's text).

import (
	"fmt"
	"strings"
)

// decodeUTF8Sig is bytes.decode("utf-8-sig"): the BOM dropped; Python's UnicodeDecodeError text for undecodable
// bytes (positions counted after the BOM, as the codec does).
func decodeUTF8Sig(data []byte) (string, error) {
	text := string(data)
	text = strings.TrimPrefix(text, "\uFEFF")
	if err := utf8Error([]byte(text)); err != nil {
		return "", err
	}
	return text, nil
}

// utf8Error is CPython's UnicodeDecodeError for data as UTF-8, nil when it decodes.
func utf8Error(data []byte) error {
	for index := 0; index < len(data); {
		lead := data[index]
		need, low, high := 0, byte(0x80), byte(0xBF)
		switch {
		case lead < 0x80:
			index++
			continue
		case lead >= 0xC2 && lead <= 0xDF:
			need = 1
		case lead >= 0xE0 && lead <= 0xEF:
			need = 2
			if lead == 0xE0 {
				low = 0xA0
			} else if lead == 0xED {
				high = 0x9F
			}
		case lead >= 0xF0 && lead <= 0xF4:
			need = 3
			if lead == 0xF0 {
				low = 0x90
			} else if lead == 0xF4 {
				high = 0x8F
			}
		default:
			return decodeFailure(data, index, index+1, "invalid start byte")
		}
		for step := 1; step <= need; step++ {
			at := index + step
			if at >= len(data) {
				return decodeFailure(data, index, len(data), "unexpected end of data")
			}
			first, last := byte(0x80), byte(0xBF)
			if step == 1 {
				first, last = low, high
			}
			if data[at] < first || data[at] > last {
				return decodeFailure(data, index, at, "invalid continuation byte")
			}
		}
		index += need + 1
	}
	return nil
}

func decodeFailure(data []byte, start, end int, reason string) error {
	if end-start <= 1 {
		return fmt.Errorf("'utf-8' codec can't decode byte 0x%02x in position %d: %s", data[start], start, reason)
	}
	return fmt.Errorf("'utf-8' codec can't decode bytes in position %d-%d: %s", start, end-1, reason)
}
