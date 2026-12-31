package lru_test

import (
	"fmt"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/helixdb/helix-foundry/backend/pkg/lru"
)

func ExampleCache() {
	c := lru.New[string](2, nil)
	c.Put("a", "first")
	c.Put("b", "second")
	c.Get("a")
	c.Put("c", "third") // drops b, used least recently
	_, b := c.Get("b")
	a, _ := c.Get("a")
	fmt.Println(a, b, c.Len())
	// Output: first false 2
}

func TestCacheWeighsItsValues(t *testing.T) {
	c := lru.New(10, func(s string) int { return len(s) })
	c.Put("a", "1234")
	c.Put("b", "5678")
	c.Put("a", "12") // replaces a and what it weighed
	c.Put("c", "abcd")
	assert.Equal(t, 3, c.Len(), "2, 4 and 4 fit")

	c.Put("d", "x")
	_, ok := c.Get("b")
	assert.False(t, ok, "the one used least recently makes room")
	assert.Equal(t, 3, c.Len())

	c.Put("e", "more than it holds")
	assert.Equal(t, 0, c.Len(), "a value heavier than the cache is not kept")
	c.Put("f", "1234567890")
	assert.Equal(t, 1, c.Len(), "and leaves its weight behind")
}

func TestNilCacheKeepsNothing(t *testing.T) {
	var c *lru.Cache[int]
	c.Put("a", 1)
	_, ok := c.Get("a")
	assert.False(t, ok)
	assert.Zero(t, c.Len())
}

func TestCacheIsSafeForConcurrentUse(t *testing.T) {
	c := lru.New[int](8, nil)
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Go(func() {
			for i := range 500 {
				key := strconv.Itoa((g + i) % 16)
				c.Put(key, i)
				c.Get(key)
			}
		})
	}
	wg.Wait()
	assert.Equal(t, 8, c.Len())
}
