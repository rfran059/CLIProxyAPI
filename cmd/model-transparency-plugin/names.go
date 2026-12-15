package main

import (
	"slices"
	"strings"
)

const minNormName = 4

var nameSuf = []string{"exp", "experimental", "latest", "preview", "free"}
var deploymentQualifiers = []string{"self", "official"}

func bareName(id string) string {
	id = strings.TrimSpace(id)
	if at := strings.LastIndex(id, "/"); at >= 0 {
		return id[at+1:]
	}
	return id
}
func normName(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range strings.ToLower(text) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}
func normalizedKeys(name string) []string {
	norm := normName(name)
	if len(norm) < minNormName {
		return nil
	}
	keys := make([]string, 0, 1+len(nameSuf))
	keys = append(keys, norm)
	for _, suffix := range nameSuf {
		keys = append(keys, norm+suffix)
	}
	return keys
}
func deployKeys(name string) []string {
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	})
	if len(words) < 2 {
		return nil
	}
	keys := make([]string, 0, 4)
	norm := normName(name)
	stripped := 0
	for len(words)-stripped >= 2 {
		qualifier := words[len(words)-stripped-1]
		if !containsStr(deploymentQualifiers, qualifier) {
			break
		}
		remaining := words[:len(words)-stripped-1]
		hasRealWord := false
		for _, word := range remaining {
			if !containsStr(deploymentQualifiers, word) {
				hasRealWord = true
				break
			}
		}
		if !hasRealWord {
			break
		}
		stripped++
		if len(norm) < len(qualifier) {
			break
		}
		norm = strings.TrimSuffix(norm, qualifier)
		if len(norm) < minNormName {
			break
		}
		keys = append(keys, norm)
		for _, suffix := range nameSuf {
			keys = append(keys, norm+suffix)
		}
	}
	return keys
}
func containsStr(list []string, want string) bool { return slices.Contains(list, want) }

type upstreamIndex struct {
	literal map[string]upModel
	exact   map[string]upModel
	exactID map[string]string
	folded  map[string]upModel
	// ambExact: exact/bare-tier
	// Kept separate so catalog
	ambExact  map[string]bool
	ambFolded map[string]bool
}

func buildIdx(models []upModel) *upstreamIndex {
	index := &upstreamIndex{
		literal:   make(map[string]upModel, len(models)),
		exact:     make(map[string]upModel, len(models)*2),
		exactID:   make(map[string]string, len(models)*2),
		folded:    make(map[string]upModel, len(models)*2),
		ambExact:  make(map[string]bool),
		ambFolded: make(map[string]bool),
	}
	for _, model := range models {
		id := model.ID
		if _, dup := index.literal[id]; !dup {
			index.literal[id] = model
		}
		addExact(index, id, id, model)
		addExact(index, strings.ToLower(id), id, model)
		if bare := bareName(id); bare != id && bare != "" {
			addExact(index, bare, id, model)
			addExact(index, strings.ToLower(bare), id, model)
		}
		if norm := normName(bareName(id)); len(norm) >= minNormName {
			addFolded(index, norm, id, model)
		}
	}
	return index
}
func addExact(index *upstreamIndex, key, id string, model upModel) {
	if key == "" {
		return
	}
	if existing, ok := index.exactID[key]; ok {
		if existing == id {
			return
		}
		delete(index.exact, key)
		delete(index.exactID, key)
		index.ambExact[key] = true
		return
	}
	if index.ambExact[key] {
		return
	}
	index.exact[key] = model
	index.exactID[key] = id
}
func addFolded(index *upstreamIndex, key, id string, model upModel) {
	if key == "" || index.ambFolded[key] {
		return
	}
	if existing, ok := index.folded[key]; ok {
		if existing.ID == id {
			return
		}
		delete(index.folded, key)
		index.ambFolded[key] = true
		return
	}
	index.folded[key] = model
}
func (index *upstreamIndex) lookup(name, alias string) (upModel, bool) {
	ident := strings.TrimSpace(name)
	if ident == "" {
		ident = strings.TrimSpace(alias)
	}
	if ident == "" {
		return upModel{}, false
	}
	// Tier 0: literal full-ID
	if model, ok := index.literal[ident]; ok {
		return model, true
	}
	if model, ok := index.exact[ident]; ok {
		return model, true
	}
	if model, ok := index.exact[strings.ToLower(ident)]; ok {
		return model, true
	}
	bare := bareName(ident)
	for _, candidate := range []string{bare, strings.ToLower(bare)} {
		if candidate == "" {
			continue
		}
		if model, ok := index.exact[candidate]; ok {
			return model, true
		}
	}
	// Ambiguity at the bare-name
	if index.ambExact[bare] || index.ambExact[strings.ToLower(bare)] {
		return upModel{}, false
	}
	for _, key := range append(normalizedKeys(bare), deployKeys(bare)...) {
		if index.ambFolded[key] {
			return upModel{}, false
		}
		if model, ok := index.folded[key]; ok {
			return model, true
		}
	}
	return upModel{}, false
}
