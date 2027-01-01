package g729

import (
	"sipconf/g729/internal/decoder"
)

// Decoder holds G.729 Annex A decoder state for one logical stream.
//
// All buffers are preallocated; DecodeFrame allocates 0 in steady state.
// Concurrent calls on the same Decoder are a data race; callers needing
// parallel decoding must own one Decoder per channel.
type Decoder struct {
	inner decoder.Decoder

	// erasureDummy is an unused placeholder bitstream buffer for
	// DecodeErasureFrame. Its content is never read (the erasure path never
	// unpacks a bitstream); it exists only so DecodeErasureFrame can satisfy
	// decoder.Decoder.Decode's packed []byte parameter without allocating a
	// fresh backing array on every call.
	erasureDummy [FrameBytes]byte
}

// NewDecoder returns a Decoder in initial state.
func NewDecoder() *Decoder {
	return &Decoder{}
}

// Reset returns the Decoder to initial state. Equivalent to using a
// fresh NewDecoder, but reuses the existing memory.
func (d *Decoder) Reset() {
	if d == nil {
		return
	}
	d.inner.Reset()
}

// DecodeFrame consumes exactly FrameBytes (10) bytes from bits and
// writes exactly FrameSamples (80) int16 samples (8 kHz mono) to out.
//
// Returns ErrUnsupportedAnnexB for the 2-byte RTP Annex B SID/CNG frame
// shape, ErrShortBitstream if len(bits) != FrameBytes, or ErrShortOutput if
// len(out) < FrameSamples. Internal state (LSP history, adaptive codebook,
// postfilter memories) is retained across calls. The decoder treats every
// 10-byte speech frame as good; call DecodeErasureFrame instead when the
// transport layer reports a frame as lost or corrupted. Annex B SID/CNG/DTX
// remains out of scope (see ErrUnsupportedAnnexB).
func (d *Decoder) DecodeFrame(bits []byte, out []int16) error {
	if d == nil {
		return ErrNilDecoder
	}
	if isAnnexBSIDFrame(bits) {
		return ErrUnsupportedAnnexB
	}
	if len(bits) != FrameBytes {
		return ErrShortBitstream
	}
	if len(out) < FrameSamples {
		return ErrShortOutput
	}
	return d.inner.Decode(bits, false, out)
}

// DecodeErasureFrame conceals one missing or corrupted G.729 frame — for
// example an RTP packet that never arrived, or one whose payload failed a
// transport-level integrity check — and writes FrameSamples (80) int16
// samples to out. Call this instead of DecodeFrame for that frame.
//
// Concealment extrapolates pitch delay, gain, and LSP state from the
// decoder's own history per the frame-erasure guidance the ITU-T G.729
// Annex A reference decoder follows; it does not decode any bitstream, so
// there is nothing to pass in place of bits. Returns ErrShortOutput if
// len(out) < FrameSamples. Internal state advances exactly as it would for a
// received frame, so callers must call this once per lost frame, in stream
// order, to keep state consistent with the remote encoder.
//
// This covers ordinary Annex A frame loss; it is unrelated to Annex B
// SID/CNG/DTX, which remains out of scope.
func (d *Decoder) DecodeErasureFrame(out []int16) error {
	if d == nil {
		return ErrNilDecoder
	}
	if len(out) < FrameSamples {
		return ErrShortOutput
	}
	return d.inner.Decode(d.erasureDummy[:], true, out)
}

// DecodeFrameEnhanced is an opt-in, non-strict decoder path for local
// listening diagnostics. Use DecodeFrame when strict decoder behavior is
// required; use this only as an audible fallback while the decoder core is
// still under black-box verification.
func (d *Decoder) DecodeFrameEnhanced(bits []byte, out []int16) error {
	if d == nil {
		return ErrNilDecoder
	}
	if isAnnexBSIDFrame(bits) {
		return ErrUnsupportedAnnexB
	}
	if len(bits) != FrameBytes {
		return ErrShortBitstream
	}
	if len(out) < FrameSamples {
		return ErrShortOutput
	}
	return d.inner.DecodeEnvelopeRecovered(bits, false, out)
}

// DecodeFramePostfilterBlend is an opt-in, non-strict listening diagnostic.
// It blends the decoder postfilter output with the pre-postfilter synthesis
// before the output high-pass filter. synthNum/den controls the synthesis
// share; for example 1/2 means 50% postfilter + 50% synthesis.
//
// Use DecodeFrame for the strict decoder path. This method exists to A/B test
// decoder-side grit/noise reduction without changing the emitted G.729 payload.
func (d *Decoder) DecodeFramePostfilterBlend(bits []byte, out []int16, synthNum, den int) error {
	if d == nil {
		return ErrNilDecoder
	}
	if isAnnexBSIDFrame(bits) {
		return ErrUnsupportedAnnexB
	}
	if len(bits) != FrameBytes {
		return ErrShortBitstream
	}
	if len(out) < FrameSamples {
		return ErrShortOutput
	}
	return d.inner.DecodePostfilterBlend(bits, false, out, synthNum, den)
}

// IsAnnexBSIDFrame reports whether bits matches the length of a G.729
// Annex B Silence Insertion Descriptor (SID) frame (2 bytes).
//
// RTP receivers can use this to detect comfort-noise / DTX packets before
// passing them to DecodeFrame. Because Annex B is unsupported, DecodeFrame
// returns ErrUnsupportedAnnexB for these frames.
func IsAnnexBSIDFrame(bits []byte) bool {
	return len(bits) == 2
}

func isAnnexBSIDFrame(bits []byte) bool {
	return IsAnnexBSIDFrame(bits)
}
