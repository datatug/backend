package api4datatug

import (
	"context"
	"sync"
)

type quickSearchReaderCall struct {
	done chan struct{}
	read func(string) ([]byte, error)
	err  error
}

func (c *quickSearchRequestCache) reader(ctx context.Context, key string, create func() (func(string) ([]byte, error), error)) (func(string) ([]byte, error), error) {
	c.mu.Lock()
	if read := c.readers[key]; read != nil {
		c.mu.Unlock()
		return read, nil
	}
	if call := c.pending[key]; call != nil {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-call.done:
			return call.read, call.err
		}
	}
	call := &quickSearchReaderCall{done: make(chan struct{})}
	if c.pending == nil {
		c.pending = map[string]*quickSearchReaderCall{}
	}
	c.pending[key] = call
	c.mu.Unlock()
	read, err := create()
	if err == nil {
		read = quickSearchMemoReader(ctx, read)
	}
	c.mu.Lock()
	call.read, call.err = read, err
	if err == nil {
		if c.readers == nil {
			c.readers = map[string]func(string) ([]byte, error){}
		}
		c.readers[key] = read
	}
	close(call.done)
	c.mu.Unlock()
	return read, err
}

type quickSearchFileCall struct {
	done chan struct{}
	body []byte
	err  error
}

func quickSearchMemoReader(ctx context.Context, source func(string) ([]byte, error)) func(string) ([]byte, error) {
	var mu sync.Mutex
	files := map[string]*quickSearchFileCall{}
	return func(path string) ([]byte, error) {
		mu.Lock()
		if call := files[path]; call != nil {
			mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-call.done:
				return call.body, call.err
			}
		}
		call := &quickSearchFileCall{done: make(chan struct{})}
		files[path] = call
		mu.Unlock()
		if err := ctx.Err(); err != nil {
			call.err = err
		} else {
			call.body, call.err = source(path)
		}
		close(call.done)
		return call.body, call.err
	}
}
