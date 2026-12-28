package enginehost

import (
	"bytes"
	"context"
	"encoding"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
)

func rawFrame(payload []byte) []byte {
	out := make([]byte, 4+len(payload))
	binary.BigEndian.PutUint32(out[:4], uint32(len(payload)))
	copy(out[4:], payload)
	return out
}

func TestFrameLengthStrictness(t *testing.T) {
	valid := []byte(`{"type":"done"}`)
	var buf bytes.Buffer
	if err := writeFrame(&buf, valid, 64); err != nil {
		t.Fatalf("write valid frame: %v", err)
	}
	got, err := readFrame(&buf, 64)
	if err != nil || !bytes.Equal(got, valid) {
		t.Fatalf("round trip got %q err %v", got, err)
	}

	cases := []struct {
		name string
		raw  []byte
		want error
	}{
		{"clean eof", nil, io.EOF},
		{"zero length", rawFrame(nil), errFrameTooLarge},
		{"over limit", rawFrame(make([]byte, 65)), errFrameTooLarge},
		{"truncated header", []byte{0, 0}, errTruncatedFrame},
		{"truncated body", append(rawFrame([]byte("abcde"))[:6], 1), errTruncatedFrame},
	}
	for _, tc := range cases {
		_, err := readFrame(bytes.NewReader(tc.raw), 64)
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
	if err := writeFrame(io.Discard, nil, 64); !errors.Is(err, errFrameTooLarge) {
		t.Fatalf("empty outbound frame: got %v", err)
	}
	if err := writeFrame(io.Discard, make([]byte, 65), 64); !errors.Is(err, errFrameTooLarge) {
		t.Fatalf("oversized outbound frame: got %v", err)
	}
}

func TestMaxFrameBoundary(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), MaxFrameBytes)
	var buf bytes.Buffer
	if err := writeFrame(&buf, payload, MaxFrameBytes); err != nil {
		t.Fatalf("max frame write: %v", err)
	}
	got, err := readFrame(&buf, MaxFrameBytes)
	if err != nil || len(got) != MaxFrameBytes {
		t.Fatalf("max frame read: len=%d err=%v", len(got), err)
	}
	var big bytes.Buffer
	big.Write([]byte{0x00, 0x80, 0x00, 0x01})
	if _, err := readFrame(&big, MaxFrameBytes); !errors.Is(err, errFrameTooLarge) {
		t.Fatalf("8MiB+1 header: got %v", err)
	}
}

func TestDecodeFrameValidShapes(t *testing.T) {
	hello := `{"type":"helloAck","protocol":1,"abiVersion":2,"manifest":{"name":"x"},"capabilities":{"formats":[{"name":"7z","extensions":["7z"],"canExtract":true,"canUpdate":true,"isHashHandler":false,"external":false}],"codecs":[],"hashers":[]},"limits":{"maxFrameBytes":8388608}}`
	fr, derr := decodeFrame([]byte(hello))
	if derr != nil || fr.kind != frameHelloAck || fr.helloAck.Protocol == nil || *fr.helloAck.Protocol != 1 {
		t.Fatalf("helloAck: %+v %v", fr, derr)
	}
	done := `{"type":"done","id":7,"status":"ok","fileCount":5,"folderCount":2,"failureCount":0,"archive":{"format":"7z","method":"LZMA2","physicalSize":10,"headersSize":2,"blockCount":1,"itemCount":1,"isSolid":false,"items":[{"index":0,"path":"a.txt","method":"LZMA2","size":3,"packedSize":3,"modified":1.5,"crc":1,"posixMode":420,"isDirectory":false,"isEncrypted":false,"hasSize":true,"hasPackedSize":true,"hasModified":true,"hasCRC":true}]}}`
	fr, derr = decodeFrame([]byte(done))
	if derr != nil || fr.kind != frameDone || fr.done.Archive == nil || len(fr.done.Archive.Items) != 1 || fr.done.Archive.Items[0].Path != "a.txt" {
		t.Fatalf("done: %+v %v", fr, derr)
	}
	for name, raw := range map[string]string{
		"prompt":      `{"type":"prompt","id":1,"promptId":2,"kind":"password","message":"need password"}`,
		"progress":    `{"type":"progress","id":1,"completed":1,"total":2,"path":"a"}`,
		"itemFailure": `{"type":"itemFailure","id":1,"path":"a","message":"bad"}`,
		"error":       `{"type":"error","code":"badFrame","message":"no"}`,
	} {
		if fr, derr := decodeFrame([]byte(raw)); derr != nil || fr == nil {
			t.Fatalf("%s: %+v %v", name, fr, derr)
		}
	}
}

func TestDecodeFrameRejectsWithoutEcho(t *testing.T) {
	const marker = "s3cr3t-MARKER-91"
	cases := []string{
		"[]",
		"null",
		"{\"type\":" + marker,
		"{\"type\":\"" + marker + "\"}",
		"{\"type\":\"done\",\"id\":1,\"status\":\"ok\",\"" + marker + "\":\"" + marker + "\"}",
		"{\"type\":\"done\",\"id\":\"" + marker + "\",\"status\":\"ok\"}",
		"{\"type\":\"done\",\"id\":1,\"status\":\"" + marker + "\"}",
		"{\"type\":\"done\",\"id\":1,\"status\":\"ok\"}{\"x\":\"" + marker + "\"}",
		"{\"type\":\"done\",\"id\":1,\"status\":\"ok\"} " + marker,
		"{\"type\":\"items\",\"id\":1,\"seq\":0,\"items\":[],\"last\":true,\"" + marker + "\":1}",
		"{\"type\":\"done\",\"id\":1,\"status\":\"ok\",\"archive\":{\"format\":\"7z\",\"" + marker + "\":\"x\"}}",
		"{\"type\":\"error\",\"message\":\"" + marker + "\"}",
		"{\"type\":\"progress\",\"id\":1,\"completed\":1,\"" + marker + "\":2}",
		"{\"type\":\"done\",\"id\":1,\"status\":\"ok\",\"archive\":{\"format\":\"7z\",\"items\":[{\"index\":0,\"" + marker + "\":1}]}}",
	}
	for i, raw := range cases {
		fr, err := decodeFrame([]byte(raw))
		if err == nil || fr != nil {
			t.Fatalf("case %d accepted: %+v", i, fr)
		}
		if err.Code != CodeEngineProtocol || err.Stage != "frame" {
			t.Fatalf("case %d code/stage: %+v", i, err)
		}
		if strings.Contains(err.Error(), marker) {
			t.Fatalf("case %d echoed rejected value: %v", i, err)
		}
	}
}

type testPrompter struct{}

func (testPrompter) Password(ctx context.Context, prompt Prompt) (Secret, error) {
	return Secret{}, nil
}

var _ Prompter = testPrompter{}

func TestSecretAndAnswerEncoding(t *testing.T) {
	password := []byte("密碼-pä\"ss\\w\nord-\t\u2028-7")
	want := string(password)
	source := append([]byte(nil), password...)
	secret := NewSecret(source)
	for i := range source {
		source[i] = 'X'
	}
	if _, ok := any(secret).(fmt.Stringer); ok {
		t.Fatalf("Secret must not implement fmt.Stringer")
	}
	if _, ok := any(&secret).(fmt.Stringer); ok {
		t.Fatalf("*Secret must not implement fmt.Stringer")
	}
	if _, ok := any(secret).(fmt.GoStringer); ok {
		t.Fatalf("Secret must not implement fmt.GoStringer")
	}
	if _, ok := any(&secret).(fmt.GoStringer); ok {
		t.Fatalf("*Secret must not implement fmt.GoStringer")
	}
	if _, ok := any(secret).(json.Marshaler); ok {
		t.Fatalf("Secret must not implement json.Marshaler")
	}
	if _, ok := any(&secret).(json.Marshaler); ok {
		t.Fatalf("*Secret must not implement json.Marshaler")
	}
	if _, ok := any(secret).(encoding.TextMarshaler); ok {
		t.Fatalf("Secret must not implement encoding.TextMarshaler")
	}
	if _, ok := any(&secret).(encoding.TextMarshaler); ok {
		t.Fatalf("*Secret must not implement encoding.TextMarshaler")
	}
	if n := reflect.TypeOf(Secret{}).NumMethod(); n != 0 {
		t.Fatalf("Secret exposes %d exported methods", n)
	}
	if n := reflect.TypeOf(&Secret{}).NumMethod(); n != 0 {
		t.Fatalf("*Secret exposes %d exported methods", n)
	}
	for _, formatted := range []string{fmt.Sprint(secret), fmt.Sprintf("%v", secret), fmt.Sprintf("%+v", secret), fmt.Sprintf("%#v", secret)} {
		if strings.Contains(formatted, "pä") || strings.Contains(formatted, "密碼") {
			t.Fatalf("secret formatted into visible text: %q", formatted)
		}
	}
	if encoded, err := json.Marshal(secret); err != nil || strings.Contains(string(encoded), "pä") {
		t.Fatalf("json.Marshal(Secret) = %q, %v", encoded, err)
	}
	raw := encodeAnswer(42, secret)
	var decoded struct {
		Type     string  `json:"type"`
		PromptID uint64  `json:"promptId"`
		Value    *string `json:"value"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("answer is not valid JSON: %v", err)
	}
	if decoded.Type != "answer" || decoded.PromptID != 42 || decoded.Value == nil || *decoded.Value != want {
		t.Fatalf("answer round trip mismatch: %+v want %q", decoded, want)
	}
	if got := string(encodeAnswer(7, Secret{})); got != `{"type":"answer","promptId":7,"value":null}` {
		t.Fatalf("zero Secret answer = %s", got)
	}
	if got := string(encodeAnswer(8, NewSecret(nil))); got != `{"type":"answer","promptId":8,"value":""}` {
		t.Fatalf("empty password answer = %s", got)
	}
	box := secret.box
	if box == nil {
		t.Fatalf("secret has no backing box")
	}
	backing := box.read()
	if len(backing) == 0 {
		t.Fatalf("secret has no backing bytes")
	}
	shared := secret
	secret.clear()
	if secret.box != nil {
		t.Fatalf("secret was not cleared")
	}
	if got := box.read(); got != nil {
		t.Fatalf("cleared box still exposes %d bytes", len(got))
	}
	if got := shared.box.read(); got != nil {
		t.Fatalf("copy still exposes %d bytes after clear", len(got))
	}
	shared.clear()
	if shared.box != nil {
		t.Fatalf("copy was not cleared")
	}
	for i, b := range backing {
		if b != 0 {
			t.Fatalf("backing byte %d survived clear", i)
		}
	}

	invalid := encodeAnswer(3, NewSecret([]byte{0xff, 'a'}))
	var dec struct {
		Value *string `json:"value"`
	}
	if err := json.Unmarshal(invalid, &dec); err != nil || dec.Value == nil || *dec.Value != "\ufffda" {
		t.Fatalf("invalid UTF-8 encoding = %q, %+v, %v", invalid, dec, err)
	}
}

type secretOuter struct{ S Secret }
type secretOuterUnexported struct{ s Secret }

// TestSecretFormattingNeverRevealsBytes covers the public formatting and JSON
// contract: no fmt verb or JSON path may print the synthetic password bytes in
// raw, decimal, hex or quoted form, including through pointers, slices, maps,
// interfaces and nested exported or unexported struct fields. Pointer and
// function addresses are debug metadata, not password material.
func TestSecretFormattingNeverRevealsBytes(t *testing.T) {
	password := []byte("FMT-SECRET-\u5bc6\u78bc-\U0001f510-'\"\\-7")
	secret := NewSecret(password)
	forbidden := []string{
		string(password),
		strings.Trim(fmt.Sprintf("%v", password), "[]"),
		hex.EncodeToString(password),
		strings.ToUpper(hex.EncodeToString(password)),
		fmt.Sprintf("% x", password),
		fmt.Sprintf("% X", password),
		fmt.Sprintf("%q", password),
	}
	check := func(label, text string) {
		t.Helper()
		for _, material := range forbidden {
			if material != "" && strings.Contains(text, material) {
				t.Errorf("%s exposed recoverable secret material: %q", label, text)
			}
		}
	}
	targets := []struct {
		name  string
		value any
	}{
		{"Secret", secret},
		{"*Secret", &secret},
		{"[]Secret", []Secret{secret}},
		{"[]*Secret", []*Secret{&secret}},
		{"map[string]Secret", map[string]Secret{"k": secret}},
		{"map[string]*Secret", map[string]*Secret{"k": &secret}},
		{"Outer{exported}", secretOuter{S: secret}},
		{"outerUnexported", secretOuterUnexported{s: secret}},
		{"*Outer{exported}", &secretOuter{S: secret}},
		{"[]any", []any{secret}},
	}
	verbs := []string{
		"%v", "%+v", "%#v", "%s", "%q", "%c", "%U", "%e", "%E", "%f", "%F",
		"%g", "%G", "%t", "%x", "%X", "%d", "%o", "%O", "%b", "%p", "%T",
		"%w", "%.6s", "%#s", "%+s", "% x", "%08x", "%-12s",
	}
	for _, target := range targets {
		for _, verb := range verbs {
			check(target.name+" fmt "+verb, fmt.Sprintf(verb, target.value))
		}
		var buf bytes.Buffer
		_, _ = fmt.Fprintf(&buf, "%s", target.value)
		_, _ = fmt.Fprintf(&buf, "%q", target.value)
		_, _ = fmt.Fprintf(&buf, "%v", target.value)
		_, _ = fmt.Fprintln(&buf, target.value)
		check(target.name+" Fprintf", buf.String())
		check(target.name+" Errorf%s", fmt.Errorf("wrap: %s", target.value).Error())
		check(target.name+" Errorf%q", fmt.Errorf("wrap: %q", target.value).Error())
		check(target.name+" Errorf%v", fmt.Errorf("wrap: %v", target.value).Error())
	}
	jsonTargets := []struct {
		name  string
		value any
	}{
		{"Secret", secret},
		{"*Secret", &secret},
		{"[]Secret", []Secret{secret}},
		{"[]*Secret", []*Secret{&secret}},
		{"map[string]Secret", map[string]Secret{"k": secret}},
		{"map[string]*Secret", map[string]*Secret{"k": &secret}},
		{"Outer{exported}", secretOuter{S: secret}},
		{"outerUnexported", secretOuterUnexported{s: secret}},
	}
	for _, target := range jsonTargets {
		encoded, err := json.Marshal(target.value)
		if err != nil {
			t.Errorf("json.Marshal(%s): %v", target.name, err)
			continue
		}
		check(target.name+" json", string(encoded))
	}
}

func TestPrompterContext(t *testing.T) {
	if prompterFromContext(context.Background()) != nil {
		t.Fatalf("background context has a prompter")
	}
	ctx := WithPrompter(context.Background(), testPrompter{})
	if got := prompterFromContext(ctx); got == nil {
		t.Fatalf("prompter was lost")
	}
	if _, ok := prompterFromContext(ctx).(testPrompter); !ok {
		t.Fatalf("wrong prompter type")
	}
}
