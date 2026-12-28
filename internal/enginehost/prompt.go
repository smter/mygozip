package enginehost

import (
	"context"
	"strconv"
	"unicode/utf8"
)

type prompterContextKey struct{}

// WithPrompter injects p into ctx for the duration of one worker operation.
// The prompter is never serialized into a plan, request or frame.
func WithPrompter(ctx context.Context, p Prompter) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, prompterContextKey{}, p)
}

// secretBox keeps the password bytes only in closure captures. Its fields are
// function values, so fmt reflection over a Secret or a containing value never
// reaches the byte slice.
type secretBox struct {
	read func() []byte
	wipe func()
}

// Secret carries a password from a Prompter to one worker answer frame. It
// deliberately exposes no String, JSON or byte accessor. fmt can only reach
// pointer and function values, so logging a Secret with any verb never prints
// the password bytes (addresses may appear). The zero Secret answers the prompt
// with null (cancel);
// use NewSecret(nil) for an empty password. The client wipes the shared bytes
// after the answer frame is written, so a Secret must not be reused for a
// second prompt.
type Secret struct {
	box *secretBox
}

// NewSecret copies value into an opaque Secret.
func NewSecret(value []byte) Secret {
	cp := append([]byte(nil), value...)
	return Secret{box: &secretBox{
		read: func() []byte { return cp },
		wipe: func() { clearBytes(cp); cp = nil },
	}}
}

func (s *Secret) clear() {
	if s == nil || s.box == nil {
		return
	}
	s.box.wipe()
	s.box = nil
}

// encodeAnswer builds one answer frame without converting the password to an
// immutable Go string. The returned buffer is cleared by the caller after the
// frame is written.
func encodeAnswer(promptID uint64, s Secret) []byte {
	payload := make([]byte, 0, 80)
	payload = append(payload, `{"type":"answer","promptId":`...)
	payload = strconv.AppendUint(payload, promptID, 10)
	payload = append(payload, `,"value":`...)
	if s.box == nil {
		payload = append(payload, "null"...)
	} else {
		payload = appendJSONString(payload, s.box.read())
	}
	return append(payload, '}')
}

// appendJSONString encodes raw UTF-8 bytes as a JSON string. Invalid UTF-8 is
// replaced with U+FFFD exactly as encoding/json would do, without first
// copying the password into a Go string.
func appendJSONString(dst, src []byte) []byte {
	dst = append(dst, '"')
	for i := 0; i < len(src); {
		b := src[i]
		if b < utf8.RuneSelf {
			switch b {
			case '"':
				dst = append(dst, '\\', '"')
			case '\\':
				dst = append(dst, '\\', '\\')
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				if b < 0x20 {
					const hex = "0123456789abcdef"
					dst = append(dst, '\\', 'u', '0', '0', hex[b>>4], hex[b&0xf])
				} else {
					dst = append(dst, b)
				}
			}
			i++
			continue
		}
		r, size := utf8.DecodeRune(src[i:])
		if r == utf8.RuneError && size == 1 {
			dst = append(dst, '\\', 'u', 'f', 'f', 'f', 'd')
			i++
			continue
		}
		if r == '\u2028' || r == '\u2029' {
			if r == '\u2028' {
				dst = append(dst, '\\', 'u', '2', '0', '2', '8')
			} else {
				dst = append(dst, '\\', 'u', '2', '0', '2', '9')
			}
			i += size
			continue
		}
		dst = append(dst, src[i:i+size]...)
		i += size
	}
	return append(dst, '"')
}
