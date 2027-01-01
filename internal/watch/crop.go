package watch

import (
	"bytes"
	"image"
	"image/jpeg"
	"slices"

	"github.com/Kron00/jiris/internal/detect"
)

const (
	maxWorkWidth  = 1280
	maxWorkHeight = 720
)

// workSize picks the working YUV420p resolution for watching a camera. It preserves native
// sub-stream pixels (no wasteful downscale on 640x360 or 1280x720 streams) and caps 1080p/4K
// main streams at 1280x720 while keeping aspect ratio and even dimensions for YUV420p.
func workSize(from, high int) (width, height int) {
	w, h := from, high
	if w > maxWorkWidth {
		h = h * maxWorkWidth / w
		w = maxWorkWidth
	}
	if h > maxWorkHeight {
		w = w * maxWorkHeight / h
		h = maxWorkHeight
	}
	w = max(w/2*2, 32)
	h = max(h/2*2, 32)
	return w, h
}

// roiRects expands connected motion blobs into generous, near-square pixel crop rectangles
// suitable for aspect-preserving object detection. Blobs that already span almost the whole
// frame are omitted because full-frame inference already sees them at full detail.
func roiRects(blobs []motionBlob, srcW, srcH, detW, detH int) []image.Rectangle {
	if len(blobs) == 0 || srcW <= 0 || srcH <= 0 {
		return nil
	}
	// Minimum crop side avoids over-zooming into tiny blurry blobs while giving distant people
	// a 2-4x boost in pixels and eliminating 16:9 -> 1:1 squishing.
	minSide := min(srcH, max(detW*3/4, 224))
	if detW > 416 {
		minSide = min(srcH, max(detW*9/16, 360))
	}
	var out []image.Rectangle
	for _, b := range blobs {
		r := b.rect.Intersect(image.Rect(0, 0, srcW, srcH))
		if r.Empty() {
			continue
		}
		// Pad by 1.35x blob extent with a minSide floor so tiny blobs get generous 3-5x context
		// while medium blobs stay tightly zoomed instead of expanding back to the full frame.
		side := max(r.Dx()*135/100, r.Dy()*135/100, minSide)
		cw := min(side, srcW)
		ch := min(side, srcH)
		// If the detector is non-square, match its aspect ratio.
		if detW != detH && detW > 0 && detH > 0 {
			ch = min(cw*detH/detW, srcH)
		}
		cw = max(cw/2*2, 32)
		ch = max(ch/2*2, 32)
		if cw >= srcW*82/100 && ch >= srcH*82/100 {
			continue // full-frame pass already covers this region at nearly the same scale
		}
		cx, cy := (r.Min.X+r.Max.X)/2, (r.Min.Y+r.Max.Y)/2
		x0 := max(0, min(srcW-cw, cx-cw/2)) &^ 1
		y0 := max(0, min(srcH-ch, cy-ch/2)) &^ 1
		rect := image.Rect(x0, y0, min(x0+cw, srcW), min(y0+ch, srcH))
		// Skip if this expanded ROI heavily overlaps a previously selected ROI.
		dup := false
		for _, prev := range out {
			inter := rect.Intersect(prev)
			if !inter.Empty() {
				ia := inter.Dx() * inter.Dy()
				minA := min(rect.Dx()*rect.Dy(), prev.Dx()*prev.Dy())
				if ia*100 >= minA*75 {
					dup = true
					break
				}
			}
		}
		if !dup {
			out = append(out, rect)
		}
	}
	return out
}

// cropYUVToRGB extracts roi from a full-range YUV420p frame (srcW x srcH) and writes a resized
// dstW x dstH RGB24 image into dst (reusing dst's capacity when large enough).
// Uses integer fixed-point math with 2x2 box averaging on Y when downscaling >= 2x.
func cropYUVToRGB(yuv []byte, srcW, srcH int, roi image.Rectangle, dstW, dstH int, dst []byte) []byte {
	need := dstW * dstH * 3
	if cap(dst) < need {
		dst = make([]byte, need)
	} else {
		dst = dst[:need]
	}
	roi = roi.Intersect(image.Rect(0, 0, srcW, srcH))
	rw, rh := roi.Dx(), roi.Dy()
	if rw <= 0 || rh <= 0 || dstW <= 0 || dstH <= 0 {
		clear(dst)
		return dst
	}
	ySize := srcW * srcH
	uvW, uvH := srcW/2, srcH/2
	uvSize := uvW * uvH
	yPlane := yuv[:ySize]
	uPlane := yuv[ySize : ySize+uvSize]
	vPlane := yuv[ySize+uvSize : ySize+2*uvSize]

	// Precompute X coordinates and weights once per call (stack-allocated for common sizes: 0 allocs).
	var x0Arr, x1Arr, wx0Arr, wx1Arr, uxArr [1024]int
	var x0s, x1s, wx0s, wx1s, uxs []int
	if dstW <= len(x0Arr) {
		x0s, x1s, wx0s, wx1s, uxs = x0Arr[:dstW], x1Arr[:dstW], wx0Arr[:dstW], wx1Arr[:dstW], uxArr[:dstW]
	} else {
		x0s = make([]int, dstW)
		x1s = make([]int, dstW)
		wx0s = make([]int, dstW)
		wx1s = make([]int, dstW)
		uxs = make([]int, dstW)
	}
	maxX := srcW - 1
	maxUX := uvW - 1
	downX := rw >= dstW*2
	stepX := max(rw/(dstW*2), 1)
	for x := range dstW {
		// 16.8 fixed point center-aligned source coordinate.
		fx := ((x*2+1)*rw*128)/dstW - 128 + roi.Min.X*256
		if fx < roi.Min.X*256 {
			fx = roi.Min.X * 256
		}
		hi := (roi.Max.X - 1) * 256
		if fx > hi {
			fx = hi
		}
		ix := fx >> 8
		if ix > maxX {
			ix = maxX
		}
		x0s[x] = ix
		var wx int
		if downX {
			// When downscaling >= 2x, blend with an offset neighbor for anti-aliased luma.
			x1s[x] = min(ix+stepX, maxX)
			wx = 128
		} else {
			x1s[x] = min(ix+1, maxX)
			wx = fx & 255
		}
		wx0s[x] = 256 - wx
		wx1s[x] = wx
		uxs[x] = min(ix>>1, maxUX)
	}

	maxY := srcH - 1
	maxUY := uvH - 1
	downY := rh >= dstH*2
	stepY := max(rh/(dstH*2), 1)

	for y := range dstH {
		fy := ((y*2+1)*rh*128)/dstH - 128 + roi.Min.Y*256
		if fy < roi.Min.Y*256 {
			fy = roi.Min.Y * 256
		}
		hi := (roi.Max.Y - 1) * 256
		if fy > hi {
			fy = hi
		}
		iy0 := min(fy>>8, maxY)
		var iy1, wy int
		if downY {
			iy1 = min(iy0+stepY, maxY)
			wy = 128
		} else {
			iy1 = min(iy0+1, maxY)
			wy = fy & 255
		}
		wy0 := 256 - wy
		rowY0 := yPlane[iy0*srcW : iy0*srcW+srcW]
		rowY1 := yPlane[iy1*srcW : iy1*srcW+srcW]
		uy := min(iy0>>1, maxUY) * uvW
		rowU := uPlane[uy : uy+uvW]
		rowV := vPlane[uy : uy+uvW]
		out := dst[y*dstW*3 : (y+1)*dstW*3]

		for x := range dstW {
			x0, x1 := x0s[x], x1s[x]
			wx0, wx1 := wx0s[x], wx1s[x]
			top := int(rowY0[x0])*wx0 + int(rowY0[x1])*wx1
			bot := int(rowY1[x0])*wx0 + int(rowY1[x1])*wx1
			yy := (top*wy0 + bot*wy + 32768) >> 16

			ux := uxs[x]
			cb := int(rowU[ux]) - 128
			cr := int(rowV[ux]) - 128

			// JFIF full-range YCbCr -> RGB (same coefficients as Go's image/color.YCbCrToRGB).
			r := yy + (91881*cr+32768)>>16
			g := yy - (22554*cb+46802*cr+32768)>>16
			b := yy + (116130*cb+32768)>>16
			if r < 0 {
				r = 0
			} else if r > 255 {
				r = 255
			}
			if g < 0 {
				g = 0
			} else if g > 255 {
				g = 255
			}
			if b < 0 {
				b = 0
			} else if b > 255 {
				b = 255
			}
			o := x * 3
			out[o] = byte(r)
			out[o+1] = byte(g)
			out[o+2] = byte(b)
		}
	}
	return dst
}

// detection carries a detector box along with whether it was truncated by an interior ROI crop edge.
type detection struct {
	detect.Box
	clipped bool
}

type roiDetections struct {
	roi   image.Rectangle
	boxes []detect.Box
}

// remapAndMerge maps crop-space detections back to full-frame [0,1] coordinates and merges
// them with full-frame detections:
//   - For needsMove labels (vehicles), every ROI crop box is marked clipped=true so only
//     full-frame detections can set vehicle position/movement or start vehicle events, full-frame
//     boxes sort ahead of crop boxes, and crop scores are never transferred onto full-frame vehicles.
//   - Clipped crop fragments touching an interior crop border (within 5%) are unconditionally
//     dropped whenever a full-frame detection of the same group overlaps or contains them.
//   - Nested same-group detections are collapsed only when at least one box came from a crop,
//     preserving distinct overlapping full-frame detections (such as adjacent parked cars).
func remapAndMerge(full []detect.Box, rois []roiDetections, srcW, srcH int) []detection {
	type candidate struct {
		box     detect.Box
		fromROI bool
		clipped bool
	}
	fullList := make([]candidate, 0, len(full))
	for _, b := range full {
		if t, ok := tidy(b.Box); ok {
			b.Box = t
			fullList = append(fullList, candidate{box: b})
		}
	}
	if len(rois) == 0 {
		out := make([]detection, len(fullList))
		for i, c := range fullList {
			out[i] = detection{Box: c.box}
		}
		return out
	}
	roiList := make([]candidate, 0, 8)
	fw, fh := float64(srcW), float64(srcH)
	for _, rd := range rois {
		rx, ry := float64(rd.roi.Min.X)/fw, float64(rd.roi.Min.Y)/fh
		rw, rh := float64(rd.roi.Dx())/fw, float64(rd.roi.Dy())/fh
		cutLeft := rd.roi.Min.X > 0
		cutTop := rd.roi.Min.Y > 0
		cutRight := rd.roi.Max.X < srcW
		cutBottom := rd.roi.Max.Y < srcH
		for _, b := range rd.boxes {
			vehicle := needsMove(b.Label)
			clipped := vehicle ||
				(cutLeft && b.Box[0] < 0.05) ||
				(cutTop && b.Box[1] < 0.05) ||
				(cutRight && b.Box[0]+b.Box[2] > 0.95) ||
				(cutBottom && b.Box[1]+b.Box[3] > 0.95)
			mapped := [4]float64{
				rx + b.Box[0]*rw,
				ry + b.Box[1]*rh,
				b.Box[2] * rw,
				b.Box[3] * rh,
			}
			t, ok := tidy(mapped)
			if !ok {
				continue
			}
			b.Box = t
			if clipped {
				// Drop clipped crop fragments (and all crop vehicle boxes overlapping a
				// full-frame vehicle) unconditionally, regardless of whether the crop scored
				// higher. Never transfer crop scores onto full-frame vehicles.
				g := group(b.Label)
				suppressed := false
				for i := range fullList {
					f := &fullList[i]
					if group(f.box.Label) != g || f.box.Score < 0.25 {
						continue
					}
					if overlap(b.Box, f.box.Box) > 0.45 || containment(b.Box, f.box.Box) > 0.65 {
						if !vehicle && b.Score > f.box.Score && b.Label == f.box.Label {
							f.box.Score = b.Score
						}
						suppressed = true
						break
					}
				}
				if suppressed {
					continue
				}
			}
			roiList = append(roiList, candidate{box: b, fromROI: true, clipped: clipped})
		}
	}
	all := make([]candidate, 0, len(fullList)+len(roiList))
	all = append(all, fullList...)
	all = append(all, roiList...)
	// Strict weak ordering: unclipped boxes (all full-frame + unclipped non-vehicle crops)
	// always sort ahead of clipped boxes (edge-clipped crops + all vehicle crops), then by score.
	slices.SortFunc(all, func(a, b candidate) int {
		if a.clipped != b.clipped {
			if !a.clipped {
				return -1
			}
			return 1
		}
		if a.box.Score > b.box.Score {
			return -1
		}
		if a.box.Score < b.box.Score {
			return 1
		}
		return 0
	})
	kept := make([]candidate, 0, len(all))
	for _, c := range all {
		g := group(c.box.Label)
		vehicle := needsMove(c.box.Label)
		areaC := c.box.Box[2] * c.box.Box[3]
		dup := false
		for i := range kept {
			k := &kept[i]
			if group(k.box.Label) != g {
				continue
			}
			if overlap(k.box.Box, c.box.Box) > 0.55 {
				if !(vehicle && c.fromROI && !k.fromROI) && c.box.Score > k.box.Score && c.box.Label == k.box.Label {
					k.box.Score = c.box.Score
				}
				dup = true
				break
			}
			// Collapse nested boxes only when at least one box came from a crop, so two
			// overlapping stationary full-frame cars do not swap and trigger false motion.
			if (c.fromROI || k.fromROI) && areaC > 0 {
				areaK := k.box.Box[2] * k.box.Box[3]
				if areaK > 0 {
					nested := max(containment(c.box.Box, k.box.Box), containment(k.box.Box, c.box.Box))
					ratio := min(areaC, areaK) / max(areaC, areaK)
					if nested > 0.85 && ratio >= 0.20 {
						if !(vehicle && c.fromROI && !k.fromROI) && c.box.Score > k.box.Score && c.box.Label == k.box.Label {
							k.box.Score = c.box.Score
						}
						dup = true
						break
					}
				}
			}
		}
		if !dup {
			kept = append(kept, c)
		}
	}
	out := make([]detection, len(kept))
	for i, k := range kept {
		out[i] = detection{Box: k.box, clipped: k.clipped}
	}
	return out
}

// containment returns intersection(a, b) / area(a).
func containment(a, b [4]float64) float64 {
	w := min(a[0]+a[2], b[0]+b[2]) - max(a[0], b[0])
	h := min(a[1]+a[3], b[1]+b[3]) - max(a[1], b[1])
	if w <= 0 || h <= 0 {
		return 0
	}
	areaA := a[2] * a[3]
	if areaA <= 0 {
		return 0
	}
	return (w * h) / areaA
}

// roiCovered says if a clear, non-small full-frame detection already covers the motion ROI.
// Small detections still trigger a zoom-in pass so distant or grouped people aren't missed.
func roiCovered(boxes []detect.Box, roi image.Rectangle, srcW, srcH int, labels []string, minScore float64) bool {
	if len(boxes) == 0 {
		return false
	}
	rbox := [4]float64{
		float64(roi.Min.X) / float64(srcW),
		float64(roi.Min.Y) / float64(srcH),
		float64(roi.Dx()) / float64(srcW),
		float64(roi.Dy()) / float64(srcH),
	}
	for _, b := range boxes {
		if b.Score < minScore || !slices.Contains(labels, b.Label) {
			continue
		}
		if b.Box[2] < 0.12 || b.Box[3] < 0.18 {
			continue
		}
		cx, cy := b.Box[0]+b.Box[2]/2, b.Box[1]+b.Box[3]/2
		if cx >= rbox[0] && cx <= rbox[0]+rbox[2] && cy >= rbox[1] && cy <= rbox[1]+rbox[3] {
			return true
		}
	}
	return false
}

// encodeYUVThumbnail encodes a YUV420p working frame directly via Go's native *image.YCbCr
// JPEG fast path (no RGBA conversion), downscaling 2x when wider than 640px for sub-millisecond
// instant event thumbnails.
func encodeYUVThumbnail(yuv []byte, w, h, displayH int, box [4]float64) []byte {
	ySize := w * h
	uvW, uvH := w/2, h/2
	uvSize := uvW * uvH
	if len(yuv) < ySize+2*uvSize {
		return nil
	}
	var img *image.YCbCr
	if w > 640 && w%4 == 0 && h%4 == 0 && displayH == h {
		// Fast 2x downsample directly in YUV420p (e.g. 1280x720 -> 640x360) in <0.3 ms.
		dw, dh := w/2, h/2
		duw, duh := dw/2, dh/2
		dy := make([]byte, dw*dh)
		du := make([]byte, duw*duh)
		dv := make([]byte, duw*duh)
		ySrc := yuv[:ySize]
		for y := range dh {
			r0 := ySrc[(y*2)*w:]
			r1 := ySrc[(y*2+1)*w:]
			dstRow := dy[y*dw:]
			for x := range dw {
				sx := x * 2
				dstRow[x] = byte((int(r0[sx]) + int(r0[sx+1]) + int(r1[sx]) + int(r1[sx+1]) + 2) >> 2)
			}
		}
		uSrc := yuv[ySize : ySize+uvSize]
		vSrc := yuv[ySize+uvSize : ySize+2*uvSize]
		for y := range duh {
			u0, u1 := uSrc[(y*2)*uvW:], uSrc[(y*2+1)*uvW:]
			v0, v1 := vSrc[(y*2)*uvW:], vSrc[(y*2+1)*uvW:]
			duRow, dvRow := du[y*duw:], dv[y*duw:]
			for x := range duw {
				sx := x * 2
				duRow[x] = byte((int(u0[sx]) + int(u0[sx+1]) + int(u1[sx]) + int(u1[sx+1]) + 2) >> 2)
				dvRow[x] = byte((int(v0[sx]) + int(v0[sx+1]) + int(v1[sx]) + int(v1[sx+1]) + 2) >> 2)
			}
		}
		img = &image.YCbCr{
			Y: dy, Cb: du, Cr: dv,
			YStride: dw, CStride: duw,
			SubsampleRatio: image.YCbCrSubsampleRatio420,
			Rect:           image.Rect(0, 0, dw, dh),
		}
	} else if displayH == h || displayH <= 0 {
		// Zero-copy view over the YUV420p planes directly into jpeg.Encode.
		img = &image.YCbCr{
			Y: yuv[:ySize], Cb: yuv[ySize : ySize+uvSize], Cr: yuv[ySize+uvSize : ySize+2*uvSize],
			YStride: w, CStride: uvW,
			SubsampleRatio: image.YCbCrSubsampleRatio420,
			Rect:           image.Rect(0, 0, w, h),
		}
	} else {
		// Squeezed sub-stream: resample height to match main stream aspect ratio in YCbCr space.
		dh := max(displayH/2*2, 2)
		duw, duh := uvW, dh/2
		dy := make([]byte, w*dh)
		du := make([]byte, duw*duh)
		dv := make([]byte, duw*duh)
		ySrc := yuv[:ySize]
		for y := range dh {
			sy := y * h / dh
			copy(dy[y*w:(y+1)*w], ySrc[sy*w:(sy+1)*w])
		}
		uSrc := yuv[ySize : ySize+uvSize]
		vSrc := yuv[ySize+uvSize : ySize+2*uvSize]
		for y := range duh {
			sy := y * uvH / duh
			copy(du[y*duw:(y+1)*duw], uSrc[sy*uvW:(sy+1)*uvW])
			copy(dv[y*duw:(y+1)*duw], vSrc[sy*uvW:(sy+1)*uvW])
		}
		img = &image.YCbCr{
			Y: dy, Cb: du, Cr: dv,
			YStride: w, CStride: duw,
			SubsampleRatio: image.YCbCrSubsampleRatio420,
			Rect:           image.Rect(0, 0, w, dh),
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 82}); err != nil {
		return nil
	}
	return withBox(out.Bytes(), box[:])
}
