package domain

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func readsOf(expressions ...string) Content {
	content := Content{}
	for i, expression := range expressions {
		content.Rules = append(content.Rules, Rule{Code: fmt.Sprintf("r%d", i), Expression: expression, Effect: EffectDeny})
	}
	return content
}

func TestReadMetadataFindsTheKeysOfTheRules(t *testing.T) {
	tests := []struct {
		name        string
		expressions []string
		all         bool
		keys        []string
	}{
		{name: "no rule"},
		{name: "a field", expressions: []string{`metadata.channel == "app"`}, keys: []string{"channel"}},
		{name: "an index", expressions: []string{`metadata["sales-channel"] == "app"`}, keys: []string{"sales-channel"}},
		{name: "has", expressions: []string{`has(metadata.risk) && asset == "BRL"`}, keys: []string{"risk"}},
		{name: "in", expressions: []string{`"risk" in metadata`}, keys: []string{"risk"}},
		{name: "the root name", expressions: []string{`.metadata.risk == "high"`}, keys: []string{"risk"}},
		{name: "every rule, once", expressions: []string{`metadata.b == "1"`, `metadata.a == "1" || metadata.b == "2"`}, keys: []string{"a", "b"}},
		{name: "inside a function", expressions: []string{`["1", "2"].exists(v, v == metadata.risk)`}, keys: []string{"risk"}},
		{name: "a key of the request", expressions: []string{`metadata[operation] == "1"`}, all: true},
		{name: "a computed key", expressions: []string{`(operation + "_risk") in metadata`}, all: true},
		{name: "every key", expressions: []string{`metadata.exists(k, k.startsWith("x"))`}, all: true},
		{name: "the size", expressions: []string{`size(metadata) > 3`}, all: true},
		{name: "one of many", expressions: []string{`metadata.a == "1"`, `size(metadata) > 3`}, all: true},
		{name: "a rule that does not compile", expressions: []string{`metadata.a ==`}, all: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := readsOf(tt.expressions...).ReadMetadata()
			if got.All != tt.all || !slices.Equal(got.Keys, tt.keys) {
				t.Errorf("reads = %+v, want all %v and %v", got, tt.all, tt.keys)
			}
		})
	}
}

func TestSplitKeepsOnlyTheNamesOfTheRest(t *testing.T) {
	reads := MetadataReads{Keys: []string{"channel"}}
	kept, dropped := reads.Split(map[string]string{"channel": "app", "document": "11144477735", "note": "x"})
	if len(kept) != 1 || kept["channel"] != "app" {
		t.Errorf("kept = %v", kept)
	}
	if dropped == nil || dropped.More || !slices.Equal(dropped.Names, []string{"document", "note"}) {
		t.Errorf("dropped = %+v", dropped)
	}
	many := map[string]string{}
	for i := range maxDroppedNames + 1 {
		many[fmt.Sprintf("k%02d", i)] = "v"
	}
	if _, dropped = reads.Split(many); len(dropped.Names) != maxDroppedNames || !dropped.More {
		t.Errorf("dropped = %+v, want %d names and more", dropped, maxDroppedNames)
	}
	for name, reads := range map[string]MetadataReads{"all": {All: true}, "every key": {Keys: []string{"channel"}}} {
		if kept, dropped = reads.Split(map[string]string{"channel": "app"}); kept["channel"] != "app" || dropped != nil {
			t.Errorf("%s: kept %v and dropped %+v", name, kept, dropped)
		}
	}
}

func TestFindMissingTellsAbsentFromNotKept(t *testing.T) {
	content := readsOf(`has(metadata.risk) && metadata.risk == "high"`, `metadata.other == "1"`)
	content.Rules[1].Asset = "USD"
	tests := []struct {
		name    string
		in      Input
		missing []string
		want    bool
	}{
		{name: "it was kept", in: Input{Asset: "BRL", Metadata: map[string]string{"risk": "low"}, Dropped: &Dropped{Names: []string{"note"}}}},
		{name: "it never came", in: Input{Asset: "BRL", Dropped: &Dropped{Names: []string{"note"}}}},
		{name: "nothing was dropped", in: Input{Asset: "BRL"}},
		{name: "it was dropped", in: Input{Asset: "BRL", Dropped: &Dropped{Names: []string{"risk"}}}, missing: []string{"risk"}, want: true},
		{name: "it may have been", in: Input{Asset: "BRL", Dropped: &Dropped{Names: []string{"note"}, More: true}}, missing: []string{"risk"}, want: true},
		{name: "for a rule of another asset", in: Input{Asset: "BRL", Dropped: &Dropped{Names: []string{"other"}}}},
		{name: "for a rule of this asset", in: Input{Asset: "USD", Dropped: &Dropped{Names: []string{"other"}}}, missing: []string{"other"}, want: true},
	}
	compiled, err := content.Compile()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if keys, got := compiled.FindMissing(tt.in); got != tt.want || !slices.Equal(keys, tt.missing) {
				t.Errorf("missing = %v, %v, want %v, %v", keys, got, tt.missing, tt.want)
			}
		})
	}
	everything, err := readsOf(`metadata.exists(k, k == "risk")`).Compile()
	if err != nil {
		t.Fatal(err)
	}
	if keys, got := everything.FindMissing(Input{Dropped: &Dropped{Names: []string{"note"}}}); !got || len(keys) != 0 {
		t.Errorf("a rule that reads every key: missing = %v, %v", keys, got)
	}
}

func TestThePolicyKeepsWhatTheDraftAndTheVersionRead(t *testing.T) {
	at := time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)
	policy, err := NewPolicy([16]byte{1}, "p", readsOf(`metadata.a == "1"`), at)
	if err != nil {
		t.Fatal(err)
	}
	require := func(step string, want ...string) {
		t.Helper()
		if got := policy.ReadKeptMetadata(); got.All || !slices.Equal(got.Keys, want) {
			t.Errorf("%s: keeps %+v, want %v", step, got, want)
		}
	}
	require("a draft", "a")
	first, _, err := policy.Publish(1, "ana", at)
	if err != nil {
		t.Fatal(err)
	}
	if err = policy.EditDraft(readsOf(`metadata.b == "1"`), 1, at); err != nil {
		t.Fatal(err)
	}
	require("a new draft", "a", "b")
	if _, _, err = policy.Publish(2, "ana", at); err != nil {
		t.Fatal(err)
	}
	require("the new version", "b")
	if _, err = policy.Revert(first, 2, "ana", at); err != nil {
		t.Fatal(err)
	}
	require("the old version again", "a", "b")
}
