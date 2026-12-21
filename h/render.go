package h

import (
	"bytes"
	"io"
	"sync"
)

const (
	// maxPooledBuffer caps the buffer a B may carry back into the pool, so a
	// single oversized render does not pin that memory for the process lifetime.
	maxPooledBuffer = 64 << 10
	// startingBuffer is the working size a pooled B's buffer is created and
	// re-primed at.
	startingBuffer = flushThreshold + 512
)

var builderPool = sync.Pool{
	New: func() any {
		return &B{
			buf:      make([]byte, 0, startingBuffer),
			openTags: make([]string, 0, 32),
		}
	},
}

func getBuilder(w io.Writer, indent string) *B {
	b := builderPool.Get().(*B)
	b.w = w
	b.indent = indent
	b.atLineStart = true
	return b
}

func putBuilder(b *B) {
	b.w = nil
	if cap(b.buf) > maxPooledBuffer {
		b.buf = make([]byte, 0, startingBuffer)
	} else {
		b.buf = b.buf[:0]
	}
	if cap(b.scratch) > maxPooledBuffer {
		b.scratch = nil
	} else {
		b.scratch = b.scratch[:0]
	}
	if len(b.openTags) > 0 {
		clear(b.openTags)
		b.openTags = b.openTags[:0]
	}
	b.indent = ""
	if cap(b.indentBuf) > maxPooledBuffer {
		b.indentBuf = nil
		b.indentCacheUnit = ""
	}
	b.atLineStart = false
	b.maxLineLen = 0
	b.err = nil
	if b.strBuf.Len() > 0 {
		b.strBuf.Reset()
	}
	if b.byteBuf.Cap() > maxPooledBuffer {
		b.byteBuf = bytes.Buffer{}
	} else if b.byteBuf.Len() > 0 {
		b.byteBuf.Reset()
	}
	builderPool.Put(b)
}

// Render runs fn against a fresh B writing to w and returns the first write
// error. Output is buffered and flushed to w before Render returns. Any tags
// left open by fn are closed defensively.
func Render(w io.Writer, fn func(*B)) error {
	if fn == nil {
		return nil
	}
	return render(w, "", fn)
}

// RenderIndent runs fn with pretty-printing using indent for each nesting level.
func RenderIndent(w io.Writer, indent string, fn func(*B)) error {
	if fn == nil {
		return nil
	}
	return render(w, indent, fn)
}

func render(w io.Writer, indent string, fn func(*B)) error {
	b := getBuilder(w, indent)
	defer putBuilder(b)
	fn(b)
	if len(b.openTags) > 0 {
		b.closeAll()
	}
	return b.Flush()
}

// RenderString renders fn to a string and panics if rendering fails.
func RenderString(fn func(*B)) string {
	if fn == nil {
		return ""
	}
	b := getBuilder(nil, "")
	b.w = &b.strBuf
	defer putBuilder(b)
	fn(b)
	if len(b.openTags) > 0 {
		b.closeAll()
	}
	if b.strBuf.Len() == 0 {
		return string(b.buf)
	}
	if err := b.Flush(); err != nil {
		panic(err)
	}
	return b.strBuf.String()
}

// RenderBytes renders fn to a byte slice and panics if rendering fails.
func RenderBytes(fn func(*B)) []byte {
	if fn == nil {
		return nil
	}
	b := getBuilder(nil, "")
	b.w = &b.byteBuf
	defer putBuilder(b)
	fn(b)
	if len(b.openTags) > 0 {
		b.closeAll()
	}
	if b.byteBuf.Len() == 0 {
		if len(b.buf) == 0 {
			return nil
		}
		return append([]byte(nil), b.buf...)
	}
	if err := b.Flush(); err != nil {
		panic(err)
	}
	return append([]byte(nil), b.byteBuf.Bytes()...)
}
