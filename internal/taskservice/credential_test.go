package taskservice

import (
	"bytes"
	"context"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/task"
)

type credentialOuterExported struct {
	Label string
	Cred  *BatchCredential
	Plain BatchCredential
}

type credentialOuterPrivate struct {
	label string
	cred  *BatchCredential
	plain BatchCredential
}

func batchCredentialForbidden(password string) []string {
	raw := []byte(password)
	return []string{
		password,
		strings.Trim(fmt.Sprintf("%v", raw), "[]"),
		hex.EncodeToString(raw),
		strings.ToUpper(hex.EncodeToString(raw)),
		fmt.Sprintf("% x", raw),
		fmt.Sprintf("% X", raw),
		fmt.Sprintf("%q", raw),
	}
}

func checkNoCredentialMaterial(t *testing.T, label, text string, forbidden []string) {
	t.Helper()
	for _, material := range forbidden {
		if material != "" && strings.Contains(text, material) {
			t.Fatalf("%s exposed recoverable credential material %q in %q", label, material, text)
		}
	}
}

// TestBatchCredentialFormattingNeverRevealsBytes covers the public formatting
// and JSON contract: no fmt verb or JSON path may print the password bytes in
// raw, decimal, hex or quoted form, including through pointer/value copies,
// slices, maps, interfaces, SubmitOptions, exported and unexported outer
// structs, and wrapped errors. Pointer and function addresses are debug
// metadata, not password material.
func TestBatchCredentialFormattingNeverRevealsBytes(t *testing.T) {
	const password = "IndOpaqueSecret-88"
	cred := NewBatchCredential([]byte(password))
	defer cred.Destroy()
	forbidden := batchCredentialForbidden(password)
	value := *cred
	targets := []struct {
		name  string
		value any
	}{
		{"BatchCredential", value},
		{"*BatchCredential", cred},
		{"[]*BatchCredential", []*BatchCredential{cred}},
		{"[]BatchCredential", []BatchCredential{value}},
		{"[]any", []any{cred, value}},
		{"map[string]*BatchCredential", map[string]*BatchCredential{"cred": cred}},
		{"map[string]BatchCredential", map[string]BatchCredential{"cred": value}},
		{"map[string]any", map[string]any{"cred": cred}},
		{"SubmitOptions", SubmitOptions{Credential: cred}},
		{"*SubmitOptions", &SubmitOptions{Credential: cred}},
		{"exported outer", credentialOuterExported{Label: "outer", Cred: cred, Plain: value}},
		{"*exported outer", &credentialOuterExported{Label: "outer", Cred: cred, Plain: value}},
		{"private outer", credentialOuterPrivate{label: "outer", cred: cred, plain: value}},
		{"*private outer", &credentialOuterPrivate{label: "outer", cred: cred, plain: value}},
		{"credential box", cred.box},
	}
	verbs := []string{
		"%v", "%+v", "%#v", "%s", "%q", "%c", "%U", "%e", "%E", "%f", "%F",
		"%g", "%G", "%t", "%x", "%X", "%d", "%o", "%O", "%b", "%p", "%T",
		"%w", "%.6s", "%#s", "%+s", "% x", "%08x", "%-12s",
	}
	for _, target := range targets {
		for _, verb := range verbs {
			checkNoCredentialMaterial(t, target.name+" fmt "+verb, fmt.Sprintf(verb, target.value), forbidden)
		}
		var buf bytes.Buffer
		_, _ = fmt.Fprintf(&buf, "%s", target.value)
		_, _ = fmt.Fprintf(&buf, "%+v", target.value)
		_, _ = fmt.Fprintf(&buf, "%#v", target.value)
		_, _ = fmt.Fprintf(&buf, "%q", target.value)
		_, _ = fmt.Fprintln(&buf, target.value)
		checkNoCredentialMaterial(t, target.name+" Fprintf", buf.String(), forbidden)
		for _, verb := range []string{"%s", "%q", "%v", "%+v", "%#v", "%x", "%X"} {
			checkNoCredentialMaterial(t, target.name+" Errorf "+verb, fmt.Errorf("credential: "+verb, target.value).Error(), forbidden)
		}
	}
	jsonTargets := []struct {
		name  string
		value any
	}{
		{"BatchCredential", value},
		{"*BatchCredential", cred},
		{"[]*BatchCredential", []*BatchCredential{cred}},
		{"[]BatchCredential", []BatchCredential{value}},
		{"map[string]*BatchCredential", map[string]*BatchCredential{"cred": cred}},
		{"map[string]BatchCredential", map[string]BatchCredential{"cred": value}},
		{"SubmitOptions", SubmitOptions{Credential: cred}},
		{"exported outer", credentialOuterExported{Label: "outer", Cred: cred, Plain: value}},
		{"private outer", credentialOuterPrivate{label: "outer", cred: cred, plain: value}},
		{"credential box", cred.box},
	}
	for _, target := range jsonTargets {
		encoded, err := json.Marshal(target.value)
		if err != nil {
			t.Fatalf("json.Marshal(%s): %v", target.name, err)
		}
		checkNoCredentialMaterial(t, target.name+" json", string(encoded), forbidden)
	}
}

// TestBatchCredentialHasNoMaskingFormatter proves the opacity comes from the
// closure-only data shape rather than a String/GoString/Format/JSON registry
// mask, and that the credential box itself holds only function values.
func TestBatchCredentialHasNoMaskingFormatter(t *testing.T) {
	cred := NewBatchCredential([]byte("MaskingSecret-8"))
	defer cred.Destroy()
	pairs := []struct {
		name  string
		value any
	}{
		{"BatchCredential", *cred},
		{"*BatchCredential", cred},
	}
	for _, pair := range pairs {
		if _, ok := pair.value.(fmt.Stringer); ok {
			t.Fatalf("%s implements fmt.Stringer", pair.name)
		}
		if _, ok := pair.value.(fmt.GoStringer); ok {
			t.Fatalf("%s implements fmt.GoStringer", pair.name)
		}
		if _, ok := pair.value.(fmt.Formatter); ok {
			t.Fatalf("%s implements fmt.Formatter", pair.name)
		}
		if _, ok := pair.value.(json.Marshaler); ok {
			t.Fatalf("%s implements json.Marshaler", pair.name)
		}
		if _, ok := pair.value.(encoding.TextMarshaler); ok {
			t.Fatalf("%s implements encoding.TextMarshaler", pair.name)
		}
	}
	for _, typ := range []reflect.Type{reflect.TypeOf(BatchCredential{}), reflect.TypeOf(&BatchCredential{})} {
		for _, method := range []string{"String", "GoString", "Format", "MarshalJSON", "MarshalText"} {
			if _, ok := typ.MethodByName(method); ok {
				t.Fatalf("%s exposes masking method %s", typ, method)
			}
		}
	}
	box, ok := reflect.TypeOf(BatchCredential{}).FieldByName("box")
	if !ok || box.Type.Kind() != reflect.Ptr || box.Type.Elem().Kind() != reflect.Struct {
		t.Fatalf("BatchCredential.box = %+v, want pointer to the closure box", box)
	}
	for i := 0; i < box.Type.Elem().NumField(); i++ {
		f := box.Type.Elem().Field(i)
		if f.Type.Kind() != reflect.Func {
			t.Fatalf("credential box field %s has kind %s, want a closure function", f.Name, f.Type.Kind())
		}
	}
}

// TestBatchCredentialHasNoReflectablePasswordBytes walks every reachable field
// of the credential, its value copy and common containers. The only place the
// password lives is closure state, which reflection and fmt cannot reach.
func TestBatchCredentialHasNoReflectablePasswordBytes(t *testing.T) {
	const password = "ReflectSecret-31"
	cred := NewBatchCredential([]byte(password))
	defer cred.Destroy()
	forbidden := batchCredentialForbidden(password)
	value := *cred
	targets := []any{
		cred,
		value,
		[]*BatchCredential{cred},
		[]BatchCredential{value},
		map[string]*BatchCredential{"cred": cred},
		SubmitOptions{Credential: cred},
		credentialOuterPrivate{label: "outer", cred: cred, plain: value},
		&credentialOuterPrivate{label: "outer", cred: cred, plain: value},
	}
	for _, target := range targets {
		var problems []string
		var walk func(path string, v reflect.Value)
		walk = func(path string, v reflect.Value) {
			if !v.IsValid() {
				return
			}
			switch v.Kind() {
			case reflect.Interface:
				if !v.IsNil() {
					walk(path, v.Elem())
				}
			case reflect.Ptr:
				if !v.IsNil() {
					walk(path+"*", v.Elem())
				}
			case reflect.Struct:
				for i := 0; i < v.NumField(); i++ {
					walk(path+"."+v.Type().Field(i).Name, v.Field(i))
				}
			case reflect.Slice, reflect.Array:
				if v.Type().Elem().Kind() == reflect.Uint8 {
					problems = append(problems, "reachable byte slice at "+path)
					return
				}
				for i := 0; i < v.Len(); i++ {
					walk(fmt.Sprintf("%s[%d]", path, i), v.Index(i))
				}
			case reflect.Map:
				iter := v.MapRange()
				for iter.Next() {
					walk(path+"[key]", iter.Key())
					walk(path+"[value]", iter.Value())
				}
			case reflect.String:
				s := v.String()
				for _, material := range forbidden {
					if material != "" && strings.Contains(s, material) {
						problems = append(problems, "reachable string at "+path+" contains credential material")
					}
				}
			}
		}
		walk("root", reflect.ValueOf(target))
		if len(problems) > 0 {
			t.Fatalf("%T exposes credential material through reflection: %s", target, strings.Join(problems, "; "))
		}
	}
}

func credentialPasswordBytes(c *BatchCredential) ([]byte, bool) {
	if c == nil || c.box == nil {
		return nil, false
	}
	var out []byte
	ok := c.box.withPassword(func(password []byte) {
		out = append([]byte(nil), password...)
	})
	return out, ok
}

// TestBatchCredentialLifecycleDestroyAndCopies covers input copying, a fresh
// Secret per answer, Destroy/IsDestroyed through a value copy, zeroization of
// the shared backing bytes, idempotence, zero value and nil pointer behavior.
func TestBatchCredentialLifecycleDestroyAndCopies(t *testing.T) {
	original := []byte("LifecycleSecret-17")
	cred := NewBatchCredential(original)
	if cred.IsDestroyed() {
		t.Fatal("new credential reports destroyed")
	}
	if got, ok := credentialPasswordBytes(cred); !ok || string(got) != string(original) {
		t.Fatalf("new credential bytes = %q, %v; want %q", got, ok, original)
	}
	original[0] = 'X'
	if got, ok := credentialPasswordBytes(cred); !ok || string(got) != "LifecycleSecret-17" {
		t.Fatalf("constructor did not copy the input: %q, %v", got, ok)
	}
	first, err := cred.Password(context.Background(), enginehost.Prompt{})
	if err != nil {
		t.Fatalf("first Password: %v", err)
	}
	second, err := cred.Password(context.Background(), enginehost.Prompt{})
	if err != nil {
		t.Fatalf("second Password: %v", err)
	}
	if first == second {
		t.Fatal("Password returned the same Secret value for two answers")
	}
	var backing []byte
	if !cred.box.withPassword(func(password []byte) { backing = password }) {
		t.Fatal("credential unexpectedly destroyed before capture")
	}
	if string(backing) != "LifecycleSecret-17" {
		t.Fatalf("shared backing bytes = %q", backing)
	}
	copied := *cred
	if copied.IsDestroyed() {
		t.Fatal("struct value copy reports destroyed")
	}
	if got, ok := credentialPasswordBytes(&copied); !ok || string(got) != "LifecycleSecret-17" {
		t.Fatalf("copied credential bytes = %q, %v", got, ok)
	}
	copied.Destroy()
	if !cred.IsDestroyed() || !copied.IsDestroyed() {
		t.Fatalf("Destroy through value copy: original destroyed=%v copy destroyed=%v, want both true", cred.IsDestroyed(), copied.IsDestroyed())
	}
	if _, err := cred.Password(context.Background(), enginehost.Prompt{}); !errors.Is(err, ErrCredentialDestroyed) {
		t.Fatalf("destroyed credential Password error = %v, want ErrCredentialDestroyed", err)
	}
	if _, err := copied.Password(context.Background(), enginehost.Prompt{}); !errors.Is(err, ErrCredentialDestroyed) {
		t.Fatalf("copied credential Password error = %v, want ErrCredentialDestroyed", err)
	}
	if cred.box.withPassword(func([]byte) { t.Fatal("destroyed credential yielded bytes") }) {
		t.Fatal("destroyed credential reports bytes available")
	}
	for i, b := range backing {
		if b != 0 {
			t.Fatalf("shared byte %d survived Destroy: %q", i, backing)
		}
	}
	cred.Destroy()
	copied.Destroy()
	if string(original) != "XifecycleSecret-17" {
		t.Fatalf("Destroy mutated the caller input: %q", original)
	}
	var zero BatchCredential
	if !zero.IsDestroyed() {
		t.Fatal("zero BatchCredential reports alive")
	}
	if _, err := zero.Password(context.Background(), enginehost.Prompt{}); !errors.Is(err, ErrCredentialDestroyed) {
		t.Fatalf("zero credential Password error = %v, want ErrCredentialDestroyed", err)
	}
	zero.Destroy()
	var nilCred *BatchCredential
	if !nilCred.IsDestroyed() {
		t.Fatal("nil credential reports alive")
	}
	if _, err := nilCred.Password(context.Background(), enginehost.Prompt{}); !errors.Is(err, ErrCredentialDestroyed) {
		t.Fatalf("nil credential Password error = %v, want ErrCredentialDestroyed", err)
	}
	nilCred.Destroy()
	empty := NewBatchCredential(nil)
	if _, err := empty.Password(context.Background(), enginehost.Prompt{}); err != nil {
		t.Fatalf("empty-password credential Password: %v", err)
	}
	if got, ok := credentialPasswordBytes(empty); !ok || len(got) != 0 {
		t.Fatalf("empty-password credential bytes = %q, %v; want empty and alive", got, ok)
	}
	empty.Destroy()
}

// TestBatchCredentialConcurrentUseAndDestroy exercises Password, IsDestroyed,
// and Destroy from many goroutines; run under -race to prove the shared
// closure state is synchronized and no answer exposes a torn password.
func TestBatchCredentialConcurrentUseAndDestroy(t *testing.T) {
	for round := 0; round < 25; round++ {
		cred := NewBatchCredential([]byte("ConcurrentSecret-23"))
		const readers = 8
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make(chan error, readers*10)
		for i := 0; i < readers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for j := 0; j < 25; j++ {
					if cred.IsDestroyed() {
						if _, err := cred.Password(context.Background(), enginehost.Prompt{}); !errors.Is(err, ErrCredentialDestroyed) {
							errs <- fmt.Errorf("destroyed Password error = %v", err)
						}
						continue
					}
					if _, err := cred.Password(context.Background(), enginehost.Prompt{}); err != nil && !errors.Is(err, ErrCredentialDestroyed) {
						errs <- fmt.Errorf("live Password error = %v", err)
					}
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			cred.Destroy()
			cred.Destroy()
		}()
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		if !cred.IsDestroyed() {
			t.Fatal("credential alive after concurrent Destroy")
		}
		if _, err := cred.Password(context.Background(), enginehost.Prompt{}); !errors.Is(err, ErrCredentialDestroyed) {
			t.Fatalf("post-race Password error = %v, want ErrCredentialDestroyed", err)
		}
	}
}

func awaitCredentialTerminal(t *testing.T, svc *Service, taskID string) TaskView {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		for _, view := range svc.Tasks() {
			if view.ID == taskID && view.State.IsTerminal() {
				return view
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s did not reach a terminal state; view=%+v", taskID, findView(svc, taskID))
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// TestBatchCredentialRealCoreReuseAndClearAfterBatch drives two encrypted
// archives through the real pinned Core in one atomic batch: the same explicit
// credential answers both engine prompts with fresh Secret copies, and the
// batch end zeros the shared backing bytes and refuses later answers.
func TestBatchCredentialRealCoreReuseAndClearAfterBatch(t *testing.T) {
	engine := openRealEngine(t)
	const password = "FreshPromptSecret-73"
	root := t.TempDir()
	destA := filepath.Join(root, "first.zip")
	destB := filepath.Join(root, "second.zip")
	if err := os.Rename(writeEncryptedZip(t, t.TempDir(), password), destA); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(writeEncryptedZip(t, t.TempDir(), password), destB); err != nil {
		t.Fatal(err)
	}
	planA := realPlanTest(t, engine, destA)
	planB := realPlanTest(t, engine, destB)
	cred := NewBatchCredential([]byte(password))
	var backing []byte
	if !cred.box.withPassword(func(p []byte) { backing = p }) {
		t.Fatal("new credential reports destroyed")
	}
	svc := newTestService(t, engine, nil)
	views, err := svc.SubmitBatch([]JobIntent{
		{BatchID: "real-fresh-secrets", CommandID: command.IDArchiveTest, Plan: planA},
		{BatchID: "real-fresh-secrets", CommandID: command.IDArchiveTest, Plan: planB},
	}, SubmitOptions{Credential: cred})
	if err != nil {
		t.Fatalf("SubmitBatch: %v", err)
	}
	if len(views) != 2 {
		t.Fatalf("SubmitBatch views = %d, want 2", len(views))
	}
	for _, view := range views {
		done := awaitCredentialTerminal(t, svc, view.ID)
		if done.State != task.Completed || done.Result == nil || done.Result.Files != 1 {
			t.Fatalf("task %s = %s result=%+v, want completed with 1 file", view.ID, done.State, done.Result)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for !cred.IsDestroyed() {
		if time.Now().After(deadline) {
			t.Fatal("batch credential not destroyed after the batch finished")
		}
		time.Sleep(time.Millisecond)
	}
	for i, b := range backing {
		if b != 0 {
			t.Fatalf("shared credential byte %d survived batch end: %q", i, backing)
		}
	}
	if _, err := cred.Password(context.Background(), enginehost.Prompt{}); !errors.Is(err, ErrCredentialDestroyed) {
		t.Fatalf("batch-destroyed Password error = %v, want ErrCredentialDestroyed", err)
	}
}
