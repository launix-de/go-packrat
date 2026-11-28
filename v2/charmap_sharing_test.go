/*
	(c) 2026 Launix, Inh. Carl-Philip Hänsch
	Author: Carl-Philip Hänsch

	Dual licensed with custom aggreements or GPLv3
*/

package packrat

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// This deliberately unknown parser takes the conservative FirstBytes branch.
// A failure consumes one byte to test Or's existing position restoration.
type dispatchFallbackParser struct {
	atom    string
	payload string
	fail    bool
}

func (p *dispatchFallbackParser) Match(s *Scanner[string]) (Node[string], bool) {
	if p.fail {
		if s.position < len(s.input) {
			s.setPosition(s.position + 1)
		}
		return Node[string]{}, false
	}
	if !strings.HasPrefix(s.remainingInput, p.atom) {
		return Node[string]{}, false
	}
	s.setPosition(s.position + len(p.atom))
	return Node[string]{Payload: p.payload}, true
}

func TestSharedCharMapPreservesEveryByteAndEOFOrder(t *testing.T) {
	a := NewAtomParser("a", "a", false, false)
	children := []Parser[string]{
		a,                                     // 0: specific a
		NewEndParser("end", false),            // 1: every byte and EOF
		NewAtomParser("b", "b", false, false), // 2: specific b
		NewOrParser[string](),                 // 3: incomplete/no-byte analysis, but NOT EOF
		NewEmptyParser("empty"),               // 4: every byte and EOF
		NewRegexParser(func(s string) string { return s }, `[ab]`, false, false), // 5
		&dispatchFallbackParser{atom: "custom", payload: "custom"},               // 6: unknown
		NewAtomParser("utf8", "\xc3\xa9", false, false),                          // 7: first UTF-8 byte
		NewRegexParser(func(s string) string { return s }, `.`, false, false),    // 8: dense
		NewRegexParser(func(s string) string { return s }, `a?`, false, false),   // 9: nullable
		a,                                    // 10: same parser pointer, separate ordered alternative must remain
		NewAtomParser("z", "z", true, false), // 11: both ASCII cases
	}
	cm, eof := buildCharMap(children)
	for b := 0; b < 256; b++ {
		want := []int{1, 3, 4, 6, 8, 9}
		switch byte(b) {
		case 'a':
			want = []int{0, 1, 3, 4, 5, 6, 8, 9, 10}
		case 'b':
			want = []int{1, 2, 3, 4, 5, 6, 8, 9}
		case 0xc3:
			want = []int{1, 3, 4, 6, 7, 8, 9}
		case 'z', 'Z':
			want = []int{1, 3, 4, 6, 8, 9, 11}
		}
		if !reflect.DeepEqual(cm[b], want) {
			t.Fatalf("byte %02x candidates = %v, want %v", b, cm[b], want)
		}
	}
	if !reflect.DeepEqual(eof, []int{1, 4, 6, 9}) {
		t.Fatalf("EOF candidates = %v, want [1 4 6 9]", eof)
	}
}

func TestSharedCharMapDefaultStorageIsImmutableAndLocal(t *testing.T) {
	children := []Parser[string]{NewEmptyParser("empty"), NewAtomParser("a", "a", false, false), NewEndParser("end", false), NewEmptyParser("third-fallback")}
	cm, _ := buildCharMap(children)
	other, _ := buildCharMap(children)
	for b := 0; b < 256; b++ {
		if b == 'a' {
			continue
		}
		if !reflect.DeepEqual(cm[b], []int{0, 2, 3}) || &cm[b][0] != &cm['b'][0] || cap(cm[b]) != len(cm[b]) {
			t.Fatalf("default byte %02x did not share the bounded fallback vector", b)
		}
	}
	if !reflect.DeepEqual(cm['a'], []int{0, 1, 2, 3}) || &cm['a'][0] == &cm['b'][0] || &cm['b'][0] == &other['b'][0] {
		t.Fatal("specific-byte merge or independent build aliases default storage")
	}
	// An append to a default header cannot overwrite the shared backing array.
	appended := append(cm['b'], 99)
	appended[0] = 77
	// A specific-byte entry also owns its own merged storage.
	cm['a'][0] = 88
	if !reflect.DeepEqual(cm['c'], []int{0, 2, 3}) || !reflect.DeepEqual(other['a'], []int{0, 1, 2, 3}) {
		t.Fatal("an independent merge/append changed immutable shared candidates")
	}
}

func TestSharedCharMapEmptyAndAllFallbackGrammars(t *testing.T) {
	empty, eof := buildCharMap([]Parser[string](nil))
	if eof != nil {
		t.Fatal("empty grammar gained EOF candidates")
	}
	for b := 0; b < 256; b++ {
		if empty[b] != nil {
			t.Fatal("empty grammar gained byte candidates")
		}
	}
	cm, eof := buildCharMap([]Parser[string]{NewEmptyParser("empty"), NewEndParser("end", false), NewOrParser[string]()})
	for b := 0; b < 256; b++ {
		if !reflect.DeepEqual(cm[b], []int{0, 1, 2}) || &cm[b][0] != &cm[0][0] {
			t.Fatal("all-fallback grammar did not retain one ordered shared vector")
		}
	}
	if !reflect.DeepEqual(eof, []int{0, 1}) {
		t.Fatalf("non-EOF incomplete analysis leaked into EOF: %v", eof)
	}
}

// Historical expansion is intentionally kept only as a test/benchmark oracle.
// It preserves the pre-change representation, independent of the new merge.
func expandedDispatchOracle[T any](subParsers []Parser[T]) (cm *[256][]int, eofCandidates []int) {
	cm = &[256][]int{}

	for idx, child := range subParsers {
		visited := make(map[any]bool)
		childBytes, canEOF := parserFirstBytes[T](child, visited)

		// Check if any byte is set
		hasBytes := false
		for b := 0; b < 256; b++ {
			if childBytes[b] {
				hasBytes = true
				break
			}
		}

		if canEOF || !hasBytes {
			// Parser can match empty, or analysis was incomplete (e.g. left
			// recursion broke the cycle with no bytes). Add to all entries.
			if canEOF {
				eofCandidates = append(eofCandidates, idx)
			}
			for b := 0; b < 256; b++ {
				cm[b] = append(cm[b], idx)
			}
		} else {
			for b := 0; b < 256; b++ {
				if childBytes[b] {
					cm[b] = append(cm[b], idx)
				}
			}
		}
	}

	return cm, eofCandidates
}

func TestSharedCharMapActualParsingAndFailureDetails(t *testing.T) {
	children := []Parser[string]{
		&dispatchFallbackParser{fail: true},
		NewAtomParser("long", "ab", false, false),
		NewAtomParser("short", "a", false, false),
		NewEndParser("eof", false),
		&dispatchFallbackParser{atom: "ax", payload: "later-custom"},
	}
	automatic := NewOrParser(children...)
	reference := NewOrParser(children...)
	expanded, eof := expandedDispatchOracle(children)
	reference.SetCharMap(*expanded)
	reference.eofCandidates = eof
	for _, input := range []string{"ab", "a", "ax", "x", "", "  ", "\n ab", "\n ax", "\xff", "aba"} {
		for _, complete := range []bool{false, true} {
			a := NewScanner[string](input, SkipWhitespaceRegex)
			b := NewScanner[string](input, SkipWhitespaceRegex)
			parse := ParsePartial[string]
			if complete {
				parse = Parse[string]
			}
			nodeA, errA := parse(automatic, a)
			nodeB, errB := parse(reference, b)
			if nodeA != nodeB || a.position != b.position || a.remainingInput != b.remainingInput || (errA == nil) != (errB == nil) {
				t.Fatalf("input %q complete=%v changed payload/success/scanner position", input, complete)
			}
			if errA != nil {
				if errA.Position != errB.Position || errA.Line != errB.Line || errA.Column != errB.Column || errA.Input != errB.Input {
					t.Fatalf("input %q changed error location/input", input)
				}
				// failureDetails ranges memo maps; compare native parser identities
				// as a multiset, normalizing only these two distinct root objects.
				counts := make(map[Parser[string]]int)
				for _, parser := range errA.FailedParsers {
					if parser == automatic {
						parser = reference
					}
					counts[parser]++
				}
				for _, parser := range errB.FailedParsers {
					counts[parser]--
				}
				for _, count := range counts {
					if count != 0 {
						t.Fatalf("input %q changed failed-parser identity/multiplicity", input)
					}
				}
			}
		}
	}
	// Independent behavioral oracles catch an accidentally shared reference bug.
	for input, want := range map[string]string{"ab": "long", "a": "short", "ax": "short", "": "eof"} {
		node, err := ParsePartial(automatic, NewScanner[string](input, nil))
		if err != nil || node.Payload != want {
			t.Fatalf("ordered parse %q = %q/%v, want %q", input, node.Payload, err, want)
		}
	}
}

func TestSharedCharMapSetAndManualOverrideLeaveOldStorageIntact(t *testing.T) {
	p := NewOrParser[string](NewEndParser("end", false), NewAtomParser("a", "a", false, false))
	if _, err := ParsePartial(p, NewScanner[string]("a", nil)); err != nil {
		t.Fatal(err)
	}
	old := p.charMap
	oldDefault := append([]int(nil), old['b']...)
	p.Set(NewAtomParser("b", "b", false, false), NewEmptyParser("empty"))
	if node, err := ParsePartial(p, NewScanner[string]("b", nil)); err != nil || node.Payload != "b" {
		t.Fatal("Set did not rebuild ordered candidates")
	}
	if node, err := ParsePartial(p, NewScanner[string]("", nil)); err != nil || node.Payload != "empty" {
		t.Fatal("Set retained stale EOF candidates")
	}
	var manual [256][]int
	manual['a'] = []int{0}
	p.SetCharMap(manual)
	if _, err := ParsePartial(p, NewScanner[string]("b", nil)); err == nil {
		t.Fatal("manual table did not override automatic dispatch")
	}
	if !reflect.DeepEqual(old['b'], oldDefault) || !reflect.DeepEqual(old['a'], []int{0, 1}) {
		t.Fatal("Set/manual override mutated an old shared map")
	}
}

func TestSharedFallbackGrammarConcurrentFirstUse(t *testing.T) {
	p := NewOrParser[string](&dispatchFallbackParser{fail: true}, NewAtomParser("a", "a", false, false), NewEndParser("end", false))
	const workers = 16
	start := make(chan struct{})
	failures := make(chan error, workers)
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for iteration := 0; iteration < 50; iteration++ {
				input, want := "a", "a"
				if iteration%2 != 0 {
					input, want = "", "end"
				}
				node, err := Parse(p, NewScanner[string](input, nil))
				if err != nil || node.Payload != want {
					failures <- fmt.Errorf("concurrent %q = %q/%v", input, node.Payload, err)
					return
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Error(err)
	}
	if !reflect.DeepEqual(p.charMap['b'], []int{0, 2}) || &p.charMap['b'][0] != &p.charMap['c'][0] {
		t.Fatal("concurrent read-only publication changed shared candidates")
	}
}

var sharedDispatchBenchmarkSink *[256][]int
var sharedDispatchEOFBenchmarkSink []int

func BenchmarkBuildCharMapFallbackStorage(b *testing.B) {
	for _, profile := range []string{"fallback-only", "mixed", "dense-specific", "no-fallback"} {
		var children []Parser[string]
		if profile != "no-fallback" {
			for i := 0; i < 64; i++ {
				children = append(children, NewEmptyParser("fallback"))
			}
		}
		if profile != "fallback-only" {
			for i := 0; i < 16; i++ {
				if profile == "dense-specific" {
					children = append(children, NewRegexParser(func(s string) string { return s }, `.`, false, false))
				} else {
					children = append(children, NewAtomParser("specific", string([]byte{byte('a' + i)}), false, false))
				}
			}
		}
		for _, builder := range []struct {
			name  string
			build func([]Parser[string]) (*[256][]int, []int)
		}{{"expanded-reference", expandedDispatchOracle[string]}, {"shared", buildCharMap[string]}} {
			b.Run(profile+"/"+builder.name, func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					sharedDispatchBenchmarkSink, sharedDispatchEOFBenchmarkSink = builder.build(children)
				}
			})
		}
	}
}

// A grammar with only nonempty, known FIRST sets must stay byte-specific. The
// complete matrix is independent of either builder's implementation.
func TestSharedCharMapNoFallbackPreservesEveryByteAndEOF(t *testing.T) {
	a := NewAtomParser("lower-a", "a", false, false)
	children := []Parser[string]{
		a,
		NewAtomParser("both-b", "b", true, false),
		NewRegexParser(func(s string) string { return s }, `[ac]`, false, false),
		a, // same parser pointer, separate ordered alternative
		NewAtomParser("utf8", "\xc3\xa9", false, false),
		NewAtomParser("nul", "\x00", false, false),
		NewAtomParser("high", "\xff", false, false),
		NewRegexParser(func(s string) string { return s }, `[0-9]`, false, false),
	}
	cm, eof := buildCharMap(children)
	if eof != nil {
		t.Fatalf("nonnullable grammar gained EOF candidates: %v", eof)
	}
	for b := 0; b < 256; b++ {
		var want []int
		switch byte(b) {
		case 'a':
			want = []int{0, 2, 3}
		case 'b', 'B':
			want = []int{1}
		case 'c':
			want = []int{2}
		case 0xc3:
			want = []int{4}
		case 0:
			want = []int{5}
		case 0xff:
			want = []int{6}
		default:
			if byte(b) >= '0' && byte(b) <= '9' {
				want = []int{7}
			}
		}
		if !reflect.DeepEqual(cm[b], want) {
			t.Fatalf("no-fallback byte %02x candidates = %v, want %v", b, cm[b], want)
		}
	}
}
