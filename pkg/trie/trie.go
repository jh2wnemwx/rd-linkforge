// Package trie is a prefix tree over the bytes of its words, used to
// autocomplete aliases.
package trie

import "slices"

// Trie holds a set of non-empty words. The zero value is not usable; call New.
// It is not safe for concurrent use.
type Trie struct {
	root *node
}

// node is one byte position. Its children are kept sorted by byte, so a walk
// in slice order visits words in ascending byte order without sorting, and a
// node pays only for the children it has.
type node struct {
	children []edge
	word     bool // a word ends here
}

// edge leads from a node to its child for byte b.
type edge struct {
	b    byte
	next *node
}

// search returns the index of the child for b, or the index where it would be
// inserted, and whether it is there.
func (n *node) search(b byte) (int, bool) {
	return slices.BinarySearchFunc(n.children, b, func(e edge, b byte) int {
		return int(e.b) - int(b)
	})
}

// child returns the child for b, or nil.
func (n *node) child(b byte) *node {
	if i, ok := n.search(b); ok {
		return n.children[i].next
	}
	return nil
}

// New returns an empty trie.
func New() *Trie {
	return &Trie{root: &node{}}
}

// Insert adds word. It returns false, and changes nothing, when word is empty
// or already there.
func (t *Trie) Insert(word string) bool {
	if word == "" {
		return false
	}
	n := t.root
	for i := 0; i < len(word); i++ {
		j, ok := n.search(word[i])
		if !ok {
			n.children = slices.Insert(n.children, j, edge{b: word[i], next: &node{}})
		}
		n = n.children[j].next
	}
	if n.word {
		return false
	}
	n.word = true
	return true
}

// Contains reports whether word is in the trie.
func (t *Trie) Contains(word string) bool {
	if word == "" {
		return false
	}
	n := t.find(word)
	return n != nil && n.word
}

// Delete removes word and reports whether it was there. Nodes that no longer
// lead to any word are pruned; a longer word that starts with word is kept.
func (t *Trie) Delete(word string) bool {
	if word == "" {
		return false
	}

	// Record the path so that empty nodes can be pruned bottom-up.
	path := make([]*node, 0, len(word)+1)
	n := t.root
	path = append(path, n)
	for i := 0; i < len(word); i++ {
		n = n.child(word[i])
		if n == nil {
			return false
		}
		path = append(path, n)
	}
	if !n.word {
		return false
	}
	n.word = false

	for i := len(word); i > 0; i-- {
		child := path[i]
		if child.word || len(child.children) > 0 {
			break
		}
		parent := path[i-1]
		j, _ := parent.search(word[i-1])
		parent.children = slices.Delete(parent.children, j, j+1)
	}
	return true
}

// WithPrefix returns the words that start with prefix (the prefix itself too, if it
// is a word), in ascending byte order. A limit of zero or less means no limit.
func (t *Trie) WithPrefix(prefix string, limit int) []string {
	words := []string{}
	n := t.find(prefix)
	if n == nil {
		return words
	}

	buf := []byte(prefix)
	var walk func(n *node) bool // returns false once the limit is reached
	walk = func(n *node) bool {
		if n.word {
			words = append(words, string(buf))
			if limit > 0 && len(words) >= limit {
				return false
			}
		}
		for _, e := range n.children {
			buf = append(buf, e.b)
			more := walk(e.next)
			buf = buf[:len(buf)-1]
			if !more {
				return false
			}
		}
		return true
	}
	walk(n)
	return words
}

// find returns the node reached by s, or nil. The empty string is the root.
func (t *Trie) find(s string) *node {
	n := t.root
	for i := 0; i < len(s) && n != nil; i++ {
		n = n.child(s[i])
	}
	return n
}
