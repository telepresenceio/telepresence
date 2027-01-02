package dns

import (
	"crypto/rand"
	"crypto/sha256"
	"strings"
	"sync"
)

// caseMark is the key of the pattern of upper and lower case letters that marks a name as looked up
// by this server. DNS compares names without regard to case, and a server that forwards a query
// passes the case on.
type caseMark [16]byte

func newCaseMark() (m caseMark) {
	_, _ = rand.Read(m[:])
	return m
}

// apply returns name with its mark. It returns name unchanged and false when name has fewer than
// two ASCII letters.
func (m *caseMark) apply(name string) (string, bool) {
	marked := []byte(strings.ToLower(name))
	hash := sha256.Sum256(append(m[:len(m):len(m)], marked...))
	letters, upper, last := 0, 0, 0
	for i, c := range marked {
		if c < 'a' || c > 'z' {
			continue
		}
		if letters < len(hash)*8 && hash[letters/8]&(1<<(letters%8)) != 0 {
			marked[i] = c - 'a' + 'A'
			upper++
		}
		letters++
		last = i
	}
	if letters < 2 {
		return name, false
	}
	// A mark has both cases, so that it differs from the usual spellings of a name.
	if upper == 0 || upper == letters {
		marked[last] ^= 'a' - 'A'
	}
	return string(marked), true
}

// nameSet is a counted set of exactly spelled names. Its zero value is empty.
type nameSet struct {
	sync.Mutex
	names map[string]int
}

func (ns *nameSet) add(name string) {
	ns.Lock()
	defer ns.Unlock()
	if ns.names == nil {
		ns.names = make(map[string]int)
	}
	ns.names[name]++
}

func (ns *nameSet) remove(name string) {
	ns.Lock()
	defer ns.Unlock()
	if ns.names[name]--; ns.names[name] <= 0 {
		delete(ns.names, name)
	}
}

func (ns *nameSet) has(name string) bool {
	ns.Lock()
	defer ns.Unlock()
	return ns.names[name] > 0
}
