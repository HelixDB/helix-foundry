// Package lru keeps values read often in a bounded amount of memory.
package lru

import (
	"container/list"
	"sync"
)

// Cache keeps the values used most recently, by key, up to a total weight.
// It is safe for concurrent use. A nil Cache keeps nothing.
type Cache[V any] struct {
	max   int
	weigh func(V) int

	mu     sync.Mutex
	weight int
	order  *list.List // of *entry[V], the most recently used first
	byKey  map[string]*list.Element
}

type entry[V any] struct {
	key    string
	value  V
	weight int
}

// New is an empty Cache that keeps values while what weigh says of them adds
// up to at most limit; with no weigh, each weighs 1.
func New[V any](limit int, weigh func(V) int) *Cache[V] {
	if weigh == nil {
		weigh = func(V) int { return 1 }
	}
	return &Cache[V]{max: limit, weigh: weigh, order: list.New(), byKey: map[string]*list.Element{}}
}

// Get is key's value, if it is kept.
func (c *Cache[V]) Get(key string) (value V, ok bool) {
	if c == nil {
		return value, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.byKey[key]
	if !ok {
		return value, false
	}
	c.order.MoveToFront(e)
	return e.Value.(*entry[V]).value, true
}

// Put keeps value as key's, dropping the values used least recently until
// the rest fit: value itself when it alone weighs more than the cache holds.
func (c *Cache[V]) Put(key string, value V) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.byKey[key]; ok {
		c.drop(old)
	}
	e := &entry[V]{key: key, value: value, weight: c.weigh(value)}
	c.byKey[key] = c.order.PushFront(e)
	c.weight += e.weight
	for c.weight > c.max {
		c.drop(c.order.Back())
	}
}

// Len is how many values are kept.
func (c *Cache[V]) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

func (c *Cache[V]) drop(e *list.Element) {
	dropped := c.order.Remove(e).(*entry[V])
	delete(c.byKey, dropped.key)
	c.weight -= dropped.weight
}
