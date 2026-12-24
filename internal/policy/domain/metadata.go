package domain

import (
	"maps"
	"slices"
)

// maxDroppedNames bounds what is kept about the metadata no rule reads: the name comes from the caller too.
const maxDroppedNames = 20

// MetadataReads is which keys of the metadata some rules read. All is a rule that goes through the whole map, or one
// nobody looked into yet.
type MetadataReads struct {
	All  bool     `json:"all,omitempty"`
	Keys []string `json:"keys,omitempty"`
}

func (m MetadataReads) Join(other MetadataReads) MetadataReads {
	if m.All || other.All {
		return MetadataReads{All: true}
	}
	keys := slices.Concat(m.Keys, other.Keys)
	slices.Sort(keys)
	return MetadataReads{Keys: slices.Compact(keys)}
}

// ReadMetadata is what the rules read. A rule that does not compile anymore reads all.
func (c Content) ReadMetadata() MetadataReads {
	out := MetadataReads{Keys: []string{}}
	for _, rule := range c.Rules {
		_, checked, err := compileExpression(rule.Expression)
		if err != nil {
			return MetadataReads{All: true}
		}
		out = out.Join(readFields(checked).metadata())
	}
	return out
}

// Dropped is what is known of the metadata that was not kept: names, never values. More is that there were others.
type Dropped struct {
	Names []string `json:"names"`
	More  bool     `json:"more,omitempty"`
}

// Split keeps the metadata some rule reads. The second answer is nil when nothing is left out.
func (m MetadataReads) Split(metadata map[string]string) (map[string]string, *Dropped) {
	if m.All || len(metadata) == 0 {
		return metadata, nil
	}
	kept, names := map[string]string{}, []string{}
	for _, key := range slices.Sorted(maps.Keys(metadata)) {
		if slices.Contains(m.Keys, key) {
			kept[key] = metadata[key]
		} else {
			names = append(names, key)
		}
	}
	if len(names) == 0 {
		return kept, nil
	}
	out := Dropped{Names: names, More: len(names) > maxDroppedNames}
	out.Names = names[:min(len(names), maxDroppedNames)]
	return kept, &out
}

// FindMissing answers whether a rule for the asset of in reads metadata that was sent and not kept, and which of the keys
// the rules name. Without the value nobody knows what the rule would say.
func (c *Compiled) FindMissing(in Input) ([]string, bool) {
	if in.Dropped == nil {
		return nil, false
	}
	var (
		keys    []string
		missing bool
	)
	for _, rule := range c.rules {
		if rule.Asset != "" && rule.Asset != in.Asset {
			continue
		}
		missing = missing || rule.reads.All
		for _, key := range rule.reads.Keys {
			_, kept := in.Metadata[key]
			if !kept && (in.Dropped.More || slices.Contains(in.Dropped.Names, key)) {
				keys, missing = append(keys, key), true
			}
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys), missing
}
