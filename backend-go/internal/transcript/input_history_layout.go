package transcript

import (
	"bytes"

	"jad/backend-go/internal/promptcache"
)

// HistoryLayout describes the items InputHistory.ReadWithLayout returned, index for index.
type HistoryLayout struct {
	// CompactionItemCount is len(cache.Items) when a compaction cache is in effect, else 0:
	// the first CompactionItemCount items are the compaction prefix.
	CompactionItemCount int
	// Continued is true for a user message that continues the turn before it (a steering
	// message, from the cache's continued_items or the record's SessionInputSteerField).
	Continued []bool
	// Kinds classifies each item for the prompt-cache layout.
	Kinds []promptcache.ItemKind
}

// itemLayout holds the layout facts of a run of history items, index for index. A memo
// keeps one next to the items it retains, so the two never disagree.
type itemLayout struct {
	continued []bool
	kinds     []promptcache.ItemKind
}

// add records the items one record expanded to; steered is the record's steer mark.
func (l *itemLayout) add(items [][]byte, steered bool) {
	for _, item := range items {
		l.continued = append(l.continued, steered)
		l.kinds = append(l.kinds, classifyItem(item))
	}
}

// appendTo appends the facts to layout.
func (l itemLayout) appendTo(layout *HistoryLayout) {
	layout.Continued = append(layout.Continued, l.continued...)
	layout.Kinds = append(layout.Kinds, l.kinds...)
}

// prefixItemLayout returns the layout facts of the compaction cache's items.
func prefixItemLayout(cache *compactionCache, prefix [][]byte) itemLayout {
	layout := itemLayout{continued: cache.continuedFlags(), kinds: make([]promptcache.ItemKind, len(prefix))}
	for index, item := range prefix {
		layout.kinds[index] = classifyItem(item)
	}
	return layout
}

// classifyItem returns the layout kind of one history item: a message (type absent or
// "message") with role user is a user message, a type ending in "_output" is a tool output,
// anything else (or bytes that are not an object) is other. It runs once per item a memo
// keeps, so it scans the top-level fields in place instead of splitting them into a slice;
// like objectFields, a repeated key counts with its last value.
func classifyItem(item []byte) promptcache.ItemKind {
	position := skipJSONSpace(item, 0)
	if position >= len(item) || item[position] != '{' {
		return promptcache.ItemOther
	}
	var typeRaw, roleRaw []byte
	position++
	for {
		position = skipJSONSpace(item, position)
		if position >= len(item) {
			return promptcache.ItemOther
		}
		if item[position] == '}' {
			break
		}
		keyEnd, err := scanJSONString(item, position)
		if err != nil {
			return promptcache.ItemOther
		}
		key := item[position:keyEnd]
		position = skipJSONSpace(item, keyEnd)
		if position >= len(item) || item[position] != ':' {
			return promptcache.ItemOther
		}
		valueStart := skipJSONSpace(item, position+1)
		valueEnd, err := scanJSONValue(item, valueStart)
		if err != nil {
			return promptcache.ItemOther
		}
		switch {
		case jsonStringIs(key, "type"):
			typeRaw = item[valueStart:valueEnd]
		case jsonStringIs(key, "role"):
			roleRaw = item[valueStart:valueEnd]
		}
		position = skipJSONSpace(item, valueEnd)
		if position < len(item) && item[position] == ',' {
			position++
		}
	}
	var itemType []byte
	if typeRaw != nil {
		inner, plain := plainJSONString(typeRaw)
		if !plain {
			decoded, isString := stringValue(typeRaw)
			if !isString {
				return promptcache.ItemOther
			}
			inner = []byte(decoded)
		}
		itemType = inner
	}
	switch {
	case len(itemType) == 0 || string(itemType) == "message":
		if roleRaw != nil && jsonStringIs(roleRaw, "user") {
			return promptcache.ItemUserMessage
		}
	case bytes.HasSuffix(itemType, []byte("_output")):
		return promptcache.ItemToolOutput
	}
	return promptcache.ItemOther
}

// jsonStringIs reports whether raw is a JSON string whose value is want, decoding it only
// when it holds escapes.
func jsonStringIs(raw []byte, want string) bool {
	if inner, plain := plainJSONString(raw); plain {
		return string(inner) == want
	}
	value, isString := stringValue(raw)
	return isString && value == want
}
