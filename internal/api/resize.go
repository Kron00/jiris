package api

import (
	"bytes"
	"container/list"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"sync"
	"time"
)

const (
	thumbCacheMaxBytes       = 16 << 20
	defaultResizeConcurrency = 2
)

// resizeLimiter bounds concurrent JPEG decodes/encodes across thumbnails and
// strips so request bursts cannot starve recording or health checks.
type resizeLimiter struct {
	once sync.Once
	sem  chan struct{}
	max  int
}

func (l *resizeLimiter) init() {
	l.once.Do(func() {
		n := l.max
		if n <= 0 {
			n = defaultResizeConcurrency
		}
		l.sem = make(chan struct{}, n)
	})
}

func (l *resizeLimiter) acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l.init()
	select {
	case l.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *resizeLimiter) release() {
	<-l.sem
}

type thumbKey struct {
	id      string
	modNano int64
	size    int64
	width   int
}

type thumbEntry struct {
	key  thumbKey
	data []byte
	box  string
}

type thumbCall struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	data    []byte
	box     string
	err     error
}

// thumbCache keeps recently resized event thumbnails in memory and coalesces
// concurrent misses for the same key so identical requests decode once.
type thumbCache struct {
	mu       sync.Mutex
	limit    int
	used     int
	order    *list.List
	items    map[thumbKey]*list.Element
	inflight map[thumbKey]*thumbCall
}

func (c *thumbCache) get(key thumbKey) ([]byte, string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		return nil, "", false
	}
	el, ok := c.items[key]
	if !ok {
		return nil, "", false
	}
	c.order.MoveToFront(el)
	entry := el.Value.(*thumbEntry)
	return entry.data, entry.box, true
}

func (c *thumbCache) put(key thumbKey, data []byte, box string) {
	if len(data) == 0 || len(data) > 1<<20 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.putLocked(key, data, box)
}

func (c *thumbCache) putLocked(key thumbKey, data []byte, box string) {
	if len(data) == 0 || len(data) > 1<<20 {
		return
	}
	if c.limit == 0 {
		c.limit = thumbCacheMaxBytes
	}
	if c.items == nil {
		c.order = list.New()
		c.items = map[thumbKey]*list.Element{}
	}
	if el, ok := c.items[key]; ok {
		entry := el.Value.(*thumbEntry)
		c.used -= len(entry.data)
		entry.data = data
		entry.box = box
		c.used += len(data)
		c.order.MoveToFront(el)
	} else {
		el := c.order.PushFront(&thumbEntry{key: key, data: data, box: box})
		c.items[key] = el
		c.used += len(data)
	}
	for c.used > c.limit {
		back := c.order.Back()
		if back == nil {
			break
		}
		entry := c.order.Remove(back).(*thumbEntry)
		delete(c.items, entry.key)
		c.used -= len(entry.data)
	}
}

// getOrLoad returns a cached thumbnail immediately or coalesces concurrent misses
// for the same key behind one bounded decode slot.
func (c *thumbCache) getOrLoad(
	ctx context.Context,
	key thumbKey,
	limiter *resizeLimiter,
	load func(context.Context) ([]byte, string, error),
) ([]byte, string, error) {
	c.mu.Lock()
	if c.items != nil {
		if el, ok := c.items[key]; ok {
			c.order.MoveToFront(el)
			entry := el.Value.(*thumbEntry)
			c.mu.Unlock()
			return entry.data, entry.box, nil
		}
	}
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return nil, "", err
	}
	if c.inflight == nil {
		c.inflight = map[thumbKey]*thumbCall{}
	}
	call, shared := c.inflight[key]
	if shared {
		call.waiters++
		c.mu.Unlock()
	} else {
		workCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		call = &thumbCall{
			done:    make(chan struct{}),
			cancel:  cancel,
			waiters: 1,
		}
		c.inflight[key] = call
		c.mu.Unlock()

		go func() {
			defer cancel()
			var data []byte
			var box string
			var err error
			func() {
				defer func() {
					if r := recover(); r != nil {
						err = fmt.Errorf("thumbnail resize panicked: %v", r)
					}
				}()
				err = limiter.acquire(workCtx)
				if err == nil {
					defer limiter.release()
					data, box, err = load(workCtx)
				}
			}()
			c.mu.Lock()
			if c.inflight[key] == call {
				delete(c.inflight, key)
			}
			if err == nil {
				c.putLocked(key, data, box)
			}
			call.data, call.box, call.err = data, box, err
			close(call.done)
			c.mu.Unlock()
		}()
	}

	select {
	case <-call.done:
		return call.data, call.box, call.err
	case <-ctx.Done():
		c.mu.Lock()
		call.waiters--
		if call.waiters == 0 {
			if c.inflight[key] == call {
				delete(c.inflight, key)
			}
			call.cancel()
		}
		c.mu.Unlock()
		return nil, "", ctx.Err()
	}
}

// eventThumbWidth maps a requested width to a small set of cacheable sizes.
// Zero means serve the original file untouched.
func eventThumbWidth(requested int) (bucket, quality int) {
	switch {
	case requested <= 0 || requested > 1080:
		return 0, 0
	case requested <= 360:
		return 320, 76
	case requested <= 720:
		return 640, 80
	default:
		return 960, 82
	}
}

// stripThumbWidth maps a requested strip width to a compact size for slow links.
// Zero means stream the stored 480px JPEG directly without decoding.
func stripThumbWidth(requested int) (bucket, quality int) {
	switch {
	case requested <= 0 || requested >= 440:
		return 0, 0
	case requested <= 260:
		return 240, 68
	default:
		return 320, 74
	}
}

// downscaleJPEG shrinks a JPEG to at most maxWidth pixels wide using area/box
// averaging directly on YCbCr planes when possible. If the input is already
// small enough or cannot be decoded, it returns src unchanged.
func downscaleJPEG(src []byte, maxWidth, quality int) ([]byte, bool) {
	if maxWidth <= 0 || len(src) < 4 {
		return src, false
	}
	img, err := jpeg.Decode(bytes.NewReader(src))
	if err != nil {
		return src, false
	}
	bounds := img.Bounds()
	srcW, srcH := bounds.Dx(), bounds.Dy()
	if srcW <= maxWidth || srcW <= 0 || srcH <= 0 {
		return src, false
	}
	dstW := maxWidth &^ 1
	if dstW < 2 {
		dstW = 2
	}
	dstH := srcH * dstW / srcW
	if dstH < 2 {
		dstH = 2
	}

	var scaled image.Image
	if ycc, ok := img.(*image.YCbCr); ok {
		scaled = downscaleYCbCr(ycc, dstW, dstH)
	} else {
		scaled = downscaleGeneric(img, dstW, dstH)
	}

	var out bytes.Buffer
	out.Grow(len(src) / 4)
	if err := jpeg.Encode(&out, scaled, &jpeg.Options{Quality: quality}); err != nil {
		return src, false
	}
	if out.Len() >= len(src) {
		return src, false
	}
	return out.Bytes(), true
}

func downscaleYCbCr(src *image.YCbCr, dstW, dstH int) *image.YCbCr {
	dst := image.NewYCbCr(image.Rect(0, 0, dstW, dstH), src.SubsampleRatio)
	srcW, srcH := src.Rect.Dx(), src.Rect.Dy()
	downscalePlane(src.Y, src.YStride, srcW, srcH, dst.Y, dst.YStride, dstW, dstH)

	srcCW, srcCH := chromaSize(srcW, srcH, src.SubsampleRatio)
	dstCW, dstCH := chromaSize(dstW, dstH, dst.SubsampleRatio)
	if srcCW > 0 && srcCH > 0 && dstCW > 0 && dstCH > 0 {
		downscalePlane(src.Cb, src.CStride, srcCW, srcCH, dst.Cb, dst.CStride, dstCW, dstCH)
		downscalePlane(src.Cr, src.CStride, srcCW, srcCH, dst.Cr, dst.CStride, dstCW, dstCH)
	}
	return dst
}

func chromaSize(w, h int, ratio image.YCbCrSubsampleRatio) (int, int) {
	switch ratio {
	case image.YCbCrSubsampleRatio420:
		return (w + 1) / 2, (h + 1) / 2
	case image.YCbCrSubsampleRatio422:
		return (w + 1) / 2, h
	case image.YCbCrSubsampleRatio440:
		return w, (h + 1) / 2
	case image.YCbCrSubsampleRatio411:
		return (w + 3) / 4, h
	case image.YCbCrSubsampleRatio410:
		return (w + 3) / 4, (h + 1) / 2
	default:
		return w, h
	}
}

func downscalePlane(src []byte, srcStride, srcW, srcH int, dst []byte, dstStride, dstW, dstH int) {
	// Fast exact 2x2 box average (e.g. 480x270 -> 240x135 or 1920x1080 -> 960x540).
	if srcW == dstW*2 && srcH == dstH*2 {
		for y := range dstH {
			r0 := (y * 2) * srcStride
			r1 := r0 + srcStride
			dr := y * dstStride
			for x := range dstW {
				sx := x * 2
				sum := int(src[r0+sx]) + int(src[r0+sx+1]) + int(src[r1+sx]) + int(src[r1+sx+1]) + 2
				dst[dr+x] = byte(sum >> 2)
			}
		}
		return
	}
	// General box average across source spans mapped to each destination pixel.
	xStarts := make([]int, dstW+1)
	for x := 0; x <= dstW; x++ {
		xStarts[x] = x * srcW / dstW
	}
	for y := range dstH {
		y0 := y * srcH / dstH
		y1 := (y + 1) * srcH / dstH
		if y1 <= y0 {
			y1 = min(y0+1, srcH)
		}
		dr := y * dstStride
		for x := range dstW {
			x0 := xStarts[x]
			x1 := xStarts[x+1]
			if x1 <= x0 {
				x1 = min(x0+1, srcW)
			}
			var sum, count int
			for sy := y0; sy < y1; sy++ {
				row := src[sy*srcStride+x0 : sy*srcStride+x1]
				for _, v := range row {
					sum += int(v)
				}
				count += len(row)
			}
			dst[dr+x] = byte((sum + count/2) / count)
		}
	}
}

func downscaleGeneric(src image.Image, dstW, dstH int) *image.RGBA {
	bounds := src.Bounds()
	srcW, srcH := bounds.Dx(), bounds.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	for y := range dstH {
		y0 := bounds.Min.Y + y*srcH/dstH
		y1 := bounds.Min.Y + (y+1)*srcH/dstH
		if y1 <= y0 {
			y1 = min(y0+1, bounds.Max.Y)
		}
		for x := range dstW {
			x0 := bounds.Min.X + x*srcW/dstW
			x1 := bounds.Min.X + (x+1)*srcW/dstW
			if x1 <= x0 {
				x1 = min(x0+1, bounds.Max.X)
			}
			var rSum, gSum, bSum, count uint32
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					r, g, b, _ := src.At(sx, sy).RGBA()
					rSum += r >> 8
					gSum += g >> 8
					bSum += b >> 8
					count++
				}
			}
			off := dst.PixOffset(x, y)
			dst.Pix[off] = byte((rSum + count/2) / count)
			dst.Pix[off+1] = byte((gSum + count/2) / count)
			dst.Pix[off+2] = byte((bSum + count/2) / count)
			dst.Pix[off+3] = 255
		}
	}
	return dst
}
