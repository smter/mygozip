package main

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func encodeFrame(t *testing.T, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := WriteFrame(&buf, payload); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}
	return buf.Bytes()
}

func TestFrameRoundTrip(t *testing.T) {
	payload := []byte(`{"type":"capabilities","id":7}`)
	encoded := encodeFrame(t, payload)
	got, err := ReadFrame(bytes.NewReader(encoded), maxFrameBytes)
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("round trip mismatch: %q", got)
	}
}

func TestFrameLengthBounds(t *testing.T) {
	for _, n := range []uint32{0, maxFrameBytes + 1} {
		hdr := []byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}
		_, err := ReadFrame(bytes.NewReader(hdr), maxFrameBytes)
		if !errors.Is(err, errFrameTooLarge) {
			t.Fatalf("length %d: err = %v, want errFrameTooLarge", n, err)
		}
	}
}

func TestFrameTruncated(t *testing.T) {
	hdr := []byte{0, 0, 0, 10, 1, 2, 3}
	_, err := ReadFrame(bytes.NewReader(hdr), maxFrameBytes)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
	}
	if _, err := ReadFrame(bytes.NewReader(nil), maxFrameBytes); err != io.EOF {
		t.Fatalf("empty stream err = %v, want io.EOF", err)
	}
}

func TestDecodeInboundRejectsSecretField(t *testing.T) {
	payload := []byte(`{"type":"inspect","id":1,"path":"/tmp/x","password":"s3cr3t-value"}`)
	_, perr := decodeInbound(payload)
	if perr == nil || perr.Code != "unknownField" {
		t.Fatalf("perr = %#v, want unknownField", perr)
	}
	if strings.Contains(perr.Message, "s3cr3t-value") {
		t.Fatalf("error echoed the rejected secret: %q", perr.Message)
	}
}

func TestDecodeInboundStrictness(t *testing.T) {
	cases := []struct {
		name string
		body string
		code string
	}{
		{"invalid json", `{"type":`, "badFrame"},
		{"trailing data", `{"type":"cancel"}{"type":"cancel"}`, "badFrame"},
		{"not object", `["cancel"]`, "badFrame"},
		{"missing type", `{"id":1}`, "badFrame"},
		{"unknown type", `{"type":"shell","id":1}`, "unknownMessage"},
		{"missing id", `{"type":"capabilities"}`, "badField"},
		{"string id", `{"type":"capabilities","id":"1"}`, "badField"},
		{"answer without promptId", `{"type":"answer","value":"x"}`, "badField"},
		{"unknown field", `{"type":"capabilities","id":1,"extra":true}`, "unknownField"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, perr := decodeInbound([]byte(tc.body))
			if perr == nil {
				t.Fatalf("decode accepted %s", tc.body)
			}
			if perr.Code != tc.code {
				t.Fatalf("code = %q, want %q (%s)", perr.Code, tc.code, perr.Message)
			}
		})
	}
}

func TestDecodeInboundValidMessages(t *testing.T) {
	valid := []string{
		`{"type":"hello","protocol":1,"client":"test","appVersion":"0"}`,
		`{"type":"inspect","id":1,"path":"/tmp/a.7z"}`,
		`{"type":"test","id":2,"path":"/tmp/a.7z"}`,
		`{"type":"extract","id":3,"path":"/tmp/a.7z","destination":"/tmp/out"}`,
		`{"type":"create","id":4,"archive":"/tmp/new.7z","format":"7z","inputs":["/tmp/in"],"properties":[{"name":"x","value":"7"}],"needsPassword":true}`,
		`{"type":"capabilities","id":5}`,
		`{"type":"answer","promptId":9,"value":"pw"}`,
		`{"type":"answer","promptId":9,"value":null}`,
		`{"type":"cancel","id":6}`,
		`{"type":"cancel"}`,
	}
	for _, body := range valid {
		if _, perr := decodeInbound([]byte(body)); perr != nil {
			t.Fatalf("decode %s: %v", body, perr)
		}
	}
}
