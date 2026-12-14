package capture

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
	"sync"
	"time"
)

const (
	FrameMagicFull  byte = 0xA1 // [0xA1][w:u16][h:u16][ts:u64][jpeg...] (13-byte header)
	FrameMagicDelta byte = 0xA2 // [0xA2][fullW:u16][fullH:u16][x:u16][y:u16][rw:u16][rh:u16][ts:u64][jpeg...] (21-byte header)
	tileSize             = 32
	keyframePeriod       = 120
)

var jpegBufPool = sync.Pool{
	New: func() any {
		return bytes.NewBuffer(make([]byte, 0, 128*1024))
	},
}

// EncodeJob is an independent immutable snapshot of either a full frame or a dirty-region patch
// ready to be JPEG-compressed concurrently on any worker goroutine.
type EncodeJob struct {
	Seq     uint64
	IsDelta bool
	FullW   int
	FullH   int
	Rect    image.Rectangle
	Img     *image.RGBA
	Quality int
}

// Encode compresses the job into its wire packet (0xA1 full frame or 0xA2 delta patch).
func (job *EncodeJob) Encode() ([]byte, error) {
	q := job.Quality
	if q < 25 {
		q = 25
	} else if q > 95 {
		q = 95
	}

	buf := jpegBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer jpegBufPool.Put(buf)

	if err := jpeg.Encode(buf, job.Img, &jpeg.Options{Quality: q}); err != nil {
		return nil, err
	}
	jpg := buf.Bytes()
	nowMs := uint64(time.Now().UnixMilli())

	if job.IsDelta {
		pkt := make([]byte, 21+len(jpg))
		pkt[0] = FrameMagicDelta
		binary.BigEndian.PutUint16(pkt[1:3], uint16(job.FullW))
		binary.BigEndian.PutUint16(pkt[3:5], uint16(job.FullH))
		binary.BigEndian.PutUint16(pkt[5:7], uint16(job.Rect.Min.X))
		binary.BigEndian.PutUint16(pkt[7:9], uint16(job.Rect.Min.Y))
		binary.BigEndian.PutUint16(pkt[9:11], uint16(job.Rect.Dx()))
		binary.BigEndian.PutUint16(pkt[11:13], uint16(job.Rect.Dy()))
		binary.BigEndian.PutUint64(pkt[13:21], nowMs)
		copy(pkt[21:], jpg)
		return pkt, nil
	}

	pkt := make([]byte, 13+len(jpg))
	pkt[0] = FrameMagicFull
	binary.BigEndian.PutUint16(pkt[1:3], uint16(job.FullW))
	binary.BigEndian.PutUint16(pkt[3:5], uint16(job.FullH))
	binary.BigEndian.PutUint64(pkt[5:13], nowMs)
	copy(pkt[13:], jpg)
	return pkt, nil
}

// DeltaTracker compares consecutive frames at sub-millisecond speed to emit minimal dirty-rectangle patches.
type DeltaTracker struct {
	prev       *image.RGBA
	seq        uint64
	framesSent uint64
	lastSentAt time.Time
}

// NewDeltaTracker initializes a per-session delta frame tracker.
func NewDeltaTracker() *DeltaTracker {
	return &DeltaTracker{}
}

// Reset forces the next frame to be encoded as a full keyframe (e.g. when monitor or resolution changes).
func (dt *DeltaTracker) Reset() {
	dt.prev = nil
	dt.framesSent = 0
}

// PrepareJob inspects curr against the previous frame and builds a thread-safe EncodeJob (or nil if screen is static).
func (dt *DeltaTracker) PrepareJob(curr *image.RGBA, quality int) *EncodeJob {
	if curr == nil {
		return nil
	}
	b := curr.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}

	needKeyframe := dt.prev == nil ||
		dt.prev.Bounds().Dx() != w ||
		dt.prev.Bounds().Dy() != h ||
		(dt.framesSent%keyframePeriod == 0)

	if !needKeyframe {
		dirty, changed := computeDirtyBoundingBox(dt.prev, curr)
		if !changed {
			// Screen is completely unchanged; emit a tiny keep-alive patch every 450ms so FPS/stream stays warm
			if time.Since(dt.lastSentAt) < 450*time.Millisecond {
				return nil
			}
			kw, kh := 32, 32
			if kw > w {
				kw = w
			}
			if kh > h {
				kh = h
			}
			dirty = image.Rect(0, 0, kw, kh)
		}

		dirtyArea := dirty.Dx() * dirty.Dy()
		totalArea := w * h
		if dirtyArea*100 < totalArea*65 {
			// Copy only the dirty rectangle into a compact standalone RGBA for the parallel encoder worker
			patch := copySubImage(curr, dirty)
			copyIntoPrev(&dt.prev, curr)
			dt.seq++
			dt.framesSent++
			dt.lastSentAt = time.Now()
			return &EncodeJob{
				Seq:     dt.seq,
				IsDelta: true,
				FullW:   w,
				FullH:   h,
				Rect:    dirty,
				Img:     patch,
				Quality: quality,
			}
		}
	}

	// Full keyframe: clone curr so capture buffer can be immediately reused for next frame
	fullClone := cloneRGBA(curr)
	copyIntoPrev(&dt.prev, curr)
	dt.seq++
	dt.framesSent++
	dt.lastSentAt = time.Now()
	return &EncodeJob{
		Seq:     dt.seq,
		IsDelta: false,
		FullW:   w,
		FullH:   h,
		Rect:    image.Rect(0, 0, w, h),
		Img:     fullClone,
		Quality: quality,
	}
}

func computeDirtyBoundingBox(prev, curr *image.RGBA) (image.Rectangle, bool) {
	w := curr.Bounds().Dx()
	h := curr.Bounds().Dy()
	pPix := prev.Pix
	cPix := curr.Pix
	pStride := prev.Stride
	cStride := curr.Stride

	minTX, minTY := w, h
	maxTX, maxTY := -1, -1

	// Tile-based scan (32x32 tiles) checking every 2nd pixel per 2nd row first, plus fine border scan
	for ty := 0; ty < h; ty += tileSize {
		th := tileSize
		if ty+th > h {
			th = h - ty
		}
		for tx := 0; tx < w; tx += tileSize {
			tw := tileSize
			if tx+tw > w {
				tw = w - tx
			}
			if tileDiffers(pPix, cPix, pStride, cStride, tx, ty, tw, th) {
				if tx < minTX {
					minTX = tx
				}
				if ty < minTY {
					minTY = ty
				}
				if tx+tw > maxTX {
					maxTX = tx + tw
				}
				if ty+th > maxTY {
					maxTY = ty + th
				}
			}
		}
	}

	if maxTX < 0 || maxTY < 0 {
		return image.Rectangle{}, false
	}

	// Align to 16-pixel MCU boundaries for seamless JPEG block edges
	minTX = (minTX / 16) * 16
	minTY = (minTY / 16) * 16
	maxTX = ((maxTX + 15) / 16) * 16
	maxTY = ((maxTY + 15) / 16) * 16
	if maxTX > w {
		maxTX = w
	}
	if maxTY > h {
		maxTY = h
	}
	return image.Rect(minTX, minTY, maxTX, maxTY), true
}

func tileDiffers(pPix, cPix []byte, pStride, cStride, tx, ty, tw, th int) bool {
	// Check every row with 8-byte (2-pixel) steps so even a 1-pixel blinking text cursor or mouse tip is caught immediately!
	rowBytes := tw * 4
	for dy := 0; dy < th; dy++ {
		pOff := (ty+dy)*pStride + tx*4
		cOff := (ty+dy)*cStride + tx*4
		pRow := pPix[pOff : pOff+rowBytes]
		cRow := cPix[cOff : cOff+rowBytes]
		if !bytes.Equal(pRow, cRow) {
			return true
		}
	}
	return false
}

func copySubImage(src *image.RGBA, r image.Rectangle) *image.RGBA {
	rw, rh := r.Dx(), r.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, rw, rh))
	srcMinX, srcMinY := src.Rect.Min.X, src.Rect.Min.Y
	rowBytes := rw * 4
	for y := 0; y < rh; y++ {
		sOff := (r.Min.Y+y-srcMinY)*src.Stride + (r.Min.X-srcMinX)*4
		dOff := y * dst.Stride
		copy(dst.Pix[dOff:dOff+rowBytes], src.Pix[sOff:sOff+rowBytes])
	}
	return dst
}

func cloneRGBA(src *image.RGBA) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	if src.Stride == dst.Stride && len(src.Pix) == len(dst.Pix) {
		copy(dst.Pix, src.Pix)
		return dst
	}
	rowBytes := b.Dx() * 4
	for y := 0; y < b.Dy(); y++ {
		sOff := y * src.Stride
		dOff := y * dst.Stride
		copy(dst.Pix[dOff:dOff+rowBytes], src.Pix[sOff:sOff+rowBytes])
	}
	return dst
}

func copyIntoPrev(prevPtr **image.RGBA, curr *image.RGBA) {
	b := curr.Bounds()
	w, h := b.Dx(), b.Dy()
	if *prevPtr == nil || (*prevPtr).Bounds().Dx() != w || (*prevPtr).Bounds().Dy() != h {
		*prevPtr = cloneRGBA(curr)
		return
	}
	dst := *prevPtr
	if curr.Stride == dst.Stride && len(curr.Pix) == len(dst.Pix) {
		copy(dst.Pix, curr.Pix)
		return
	}
	rowBytes := w * 4
	for y := 0; y < h; y++ {
		copy(dst.Pix[y*dst.Stride:y*dst.Stride+rowBytes], curr.Pix[y*curr.Stride:y*curr.Stride+rowBytes])
	}
}
