package g729

import (
	"io"

	"sipconf/g729/internal/bitstream"
	"sipconf/g729/internal/gain"
	"sipconf/g729/internal/lpc"
	"sipconf/g729/internal/lsp"
	"sipconf/g729/internal/pcm"
	"sipconf/g729/internal/postfilter"
	"sipconf/g729/internal/synth"
)

// Encoder holds G.729 Annex A encoder state for one logical stream.
//
// All buffers are preallocated; EncodeFrame allocates 0 in steady state.
// Concurrent calls on the same Encoder are a data race; callers needing
// parallel encoding must own one Encoder per channel.
type Encoder struct {
	profile       EncoderProfile
	qualityTuning encoderQualityTuning

	pre pcm.PreProcessor

	// §5.3 preallocated histories.
	oldSpeech  [240]int16
	oldWspeech [143]int16
	oldExc     [154]int16
	lspOld     [10]int16
	pastQuaEn  [4]int16
	freqPrev   [4][10]int16

	// FIX-3-B (Phase 2a INT-1 d10): count of frames that triggered the
	// anti-palindromic LP guard in lpcStep (LPToLSP returned
	// ErrLPCNonStable → previous-frame LSP reuse). Diagnostic-only;
	// not gating. Per spec §3.2.6 stability-and-reuse precedent.
	lspReuseCount uint64

	// Phase 2b INT-0: open-loop pitch state.
	//
	// aQ12Latest caches the order-10 analysis LP polynomial (Q12) produced
	// by the most recent lpcStep call for diagnostics. The production
	// openloopStep path uses aHatSF1/aHatSF2, i.e. the reconstructed
	// quantized LP polynomials, per Annex A §A.3.2.5 and §A.3.3.
	//
	// lpResidualMem and swMem are the §A.3.3 filter memories owned
	// by the encoder per the I10 / Phase-2a state-isolation
	// doctrine: the openloop package's helpers are pure on these
	// pointers and the root encoder coordinates lifetime.
	//
	// tOp records the most recently computed open-loop pitch
	// T_op ∈ [20,143] so Phase 2c (closed-loop refinement) can
	// recover the search centre without re-running §A.3.4.
	aQ12Latest    [lpc.LPCOrder + 1]int16
	lpResidualMem [10]int16
	swMem         [10]int16
	tOp           int16

	// Phase 2c INT-0: closed-loop pitch state.
	//
	// lspDec mirrors the decoder-side LSP reconstruction so the
	// encoder can derive the per-subframe quantized LP polynomials
	// Â (Q12) used by the closed-loop filters per I-2c-2 (plan
	// §0). It is advanced exactly once per frame inside lpcStep
	// after Quantize selects the LSP indices.
	//
	// aHatSF1 / aHatSF2 cache those per-subframe Â vectors so that
	// closedloopStep(0) and closedloopStep(1) read the right
	// polynomial without re-running the LSP→LP chain.
	//
	// swMemErr is the §A.3.10 weighted-error memory ew(n) for
	// the target filter 1/Â(z/γ); committed at the end of every
	// subframe per eq. A.10 after both adaptive and fixed gains are
	// quantized.
	//
	// lpResidualMemQ is the analysis-filter memory for residual
	// r(n) computed via the QUANTIZED Â. It is separate from the
	// frame-level open-loop lpResidualMem because closed-loop commits at
	// subframe boundaries while open-loop advances once per 80-sample frame.
	//
	// oldExc holds the trailing past excitation u(-1..-LookbackExc)
	// in chronological order, with oldExc[len-1] = u(-1). Updated
	// per subframe after gain quantization by shifting left by
	// SubframeLen and appending u(n) = ĝp·v(n) + ĝc·c(n).
	//
	// intT1 caches the subframe-1 integer winner so closedloopStep(1)
	// can centre its 10-lag P2 search window per §4.1.3 (lines
	// 1512–1523) via closedloop.Subframe2Window.
	//
	// frac1 / frac2 / intT2 + p1 / p0 / p2 store the per-frame
	// pitch-bit outputs; future bit-packing tasks (Phase 2g) will
	// drain them into the 80-bit frame layout.
	lspDec         lsp.Decoder
	aHatSF1        [lpc.LPCOrder + 1]int16
	aHatSF2        [lpc.LPCOrder + 1]int16
	swMemErr       [10]int16
	lpResidualMemQ [10]int16
	intT1          int16
	intT2          int16
	frac1          int8
	frac2          int8
	p1             uint8
	p0             uint8
	p2             uint8

	// Phase 2d INT-0: fixed-codebook + gain quantization state.
	//
	// prevGpQ14 caches the quantized adaptive-codebook gain ĝp from
	// the previous subframe so CB-4 (BuildCode) can derive the
	// harmonic-enhancement coefficient β per §3.8 eq. 47. At cold
	// start (first subframe of stream) this is 0.
	//
	// prevTaming is the §3.9.2 sticky taming flag (currently a
	// per-subframe diagnostic; the eq. 73/74 quantizer codebooks
	// are non-negative so taming is one-sided).
	//
	// s{1,2} / c{1,2} / ga{1,2} / gb{1,2} hold the per-frame FCB +
	// gain bits for Phase 2f bitstream packing (S = 4 bits; C =
	// 13 bits; GA = 3 bits; GB = 4 bits).
	prevGpQ14  int16
	prevTaming bool
	s1, s2     uint8
	c1, c2     uint16
	ga1, gb1   uint8
	ga2, gb2   uint8

	// Quality-profile decoder mirror used only to avoid pathological
	// full-scale output on very loud inputs. It does not affect the core
	// Annex A search path; it only reranks gain candidates when the
	// initially selected standard payload would clip after local decode.
	qualityGainDec    gain.Decoder
	qualitySynth      synth.Synthesizer
	qualityPostfilter postfilter.Postfilter
	qualityPastExc    [153]int16
	qualityPrevGpQ14  int16
	qualityHPX        [2]int16
	qualityHPY        [2]int32
	qualityLastOutput encoderQualityOutputScore

	// Diagnostic counters for focused FCB search complexity. They track how
	// many first-three-pulse prefixes entered the fourth loop; encoder output
	// is unaffected.
	qualityFCBThresholdEntriesFrame  int
	qualityFCBThresholdEntriesLast   int
	coreFCBThresholdEntriesRemaining int
	qualityFCBClipCooldown           int
	qualityOpenLoopClipCooldown      int

	// Phase 2f PACK-1: per-frame LSP VQ indices retained from
	// lpcStep so buildBitstreamFrame can compose the §4.2.1 + Table 8
	// 80-bit packed frame. Mirrors the p1/p0/p2 + s/c/ga/gb pattern
	// above. Widths per Table 8: L0=1, L1=7, L2=5, L3=5.
	l0, l1, l2, l3 uint16

	// Phase 2f API-2: streaming Write/Flush state.
	//
	// streamBuf is the PCM tail buffer holding 0..FrameSamples-1
	// samples not yet emitted as a frame. streamBufLen counts the
	// valid samples. streamSink is the destination io.Writer (nil
	// for non-streaming Encoder instances; (*Encoder).Write returns
	// ErrNoStreamSink in that case).
	//
	// OQ-FLUSH-PAD pin: Flush zero-pads any partial trailing frame
	// to FrameSamples with 0x0000 (linear-PCM silence) and emits
	// one final 10-byte frame. Plan §1 I-2f-3 + §10 OQ-FLUSH-PAD.
	//
	// streamPacked is the per-frame packed-byte scratch reused
	// across Write/Flush; promoting it to a receiver field keeps
	// the streamSink.Write(streamPacked[:]) interface call from
	// escaping the slice header onto the heap. INT-2 zero-alloc.
	streamBuf    [FrameSamples]int16
	streamPacked [FrameBytes]byte
	streamBufLen int
	streamSink   io.Writer

	// Per-block state owners.
	lpc lpc.Analyzer
}

// EncoderProfile selects the encoder-side search policy. All profiles emit
// standard 10-byte G.729 frames; none is an ITU byte-exact conformance claim.
type EncoderProfile uint8

const (
	// EncoderProfileCore is the product default profile. It disables
	// repository-local quality heuristics that widen or bias the encoder search
	// while preserving normal 10-byte G.729 frame compatibility.
	EncoderProfileCore EncoderProfile = iota

	// EncoderProfileQuality enables the older broad standard-compatible encoder
	// search heuristics tuned by black-box executable decode metrics. It remains
	// available only for diagnostics; the product default is EncoderProfileCore.
	EncoderProfileQuality

	// EncoderProfileQualityAnnexALSP explicitly selects the quality profile
	// with the sequential Annex A LSP quantizer. EncoderProfileQuality uses a
	// wider encoder-side LSP search while still emitting standard LSP indices.
	EncoderProfileQualityAnnexALSP

	// EncoderProfileQualityClean is a listening-diagnostic quality profile that
	// disables normalized closed-loop pitch reranking and uses stricter
	// decoder-in-loop gain repair with a stronger high-residual preference. It
	// is intended to compare a smoother, bcg729-like candidate against the
	// default quality profile.
	EncoderProfileQualityClean

	// EncoderProfileQualityCleanSNR is a listening-diagnostic variant of
	// EncoderProfileQualityClean that keeps the older high-SNR gain-repair
	// preference. It is useful for A/B testing clarity against the smoother
	// high-residual-aware clean profile.
	EncoderProfileQualityCleanSNR

	// EncoderProfileQualityCleanSmooth is a listening-diagnostic variant that
	// applies the clean pitch policy with a lower decoder-in-loop repair
	// threshold and stronger high-residual preference. It deliberately trades
	// some waveform SNR for more headroom and a smoother bitstream candidate.
	EncoderProfileQualityCleanSmooth

	// EncoderProfileQualityCleanVoiced is a listening-diagnostic variant that
	// keeps the clean pitch policy and allows gain repair to prefer a slightly
	// stronger adaptive-codebook gain when MSE and high-residual scores remain
	// close. This tests whether reducing fixed-codebook roughness is more
	// audible than the small objective-score tradeoff.
	EncoderProfileQualityCleanVoiced

	// EncoderProfileQualityCleanDegrit is a listening-diagnostic variant that
	// keeps the clean pitch policy and allows gain repair to prefer lower
	// fixed-codebook gain correction when adaptive gain is not reduced and the
	// objective-score tradeoff remains bounded.
	EncoderProfileQualityCleanDegrit

	// EncoderProfileQualityCleanHarmonic is a listening-diagnostic variant
	// that keeps the clean pitch policy and, on voiced subframes, allows gain
	// repair to trade a bounded score loss for higher adaptive gain and lower
	// fixed-codebook correction.
	EncoderProfileQualityCleanHarmonic

	// EncoderProfileQualityCleanHarmonicStrong is a stronger listening
	// diagnostic variant of EncoderProfileQualityCleanHarmonic. It allows a
	// wider bounded tradeoff toward harmonic/adaptive energy to test whether
	// residual grit decreases before speech becomes too muffled.
	EncoderProfileQualityCleanHarmonicStrong

	// EncoderProfileQualityCleanHarmonicDeep pushes the harmonic/adaptive gain
	// tradeoff beyond EncoderProfileQualityCleanHarmonicStrong. It is intended
	// to locate the grit-vs-muffling boundary in listening tests.
	EncoderProfileQualityCleanHarmonicDeep

	// EncoderProfileQualityCleanFCBRerank is a listening-diagnostic variant
	// that keeps the clean pitch policy and reranks a small fixed-codebook
	// candidate set with the decoder-in-loop residual score before gain repair.
	EncoderProfileQualityCleanFCBRerank

	// EncoderProfileQualityPESQ is a numeric diagnostic profile. It keeps a
	// smaller encoder-side search set but enables native reconstructed-gain
	// search, gain clip repair, and fixed-codebook residual reranking.
	EncoderProfileQualityPESQ

	// EncoderProfileQualityPESQDegrit is a listening-diagnostic variant of the
	// PESQ candidate that also enables bounded gain MSE/noise repair. It usually
	// gives up PESQ score for lower high-residual energy, so it exists only for
	// blind tests around the user-reported gritty/smoky artifact.
	EncoderProfileQualityPESQDegrit

	// EncoderProfileCoreClipRepair is a listening-diagnostic variant of Core.
	// It keeps Core's narrow search policy and only enables decoder-in-loop gain
	// clip repair when the selected gain would produce near-clipped output.
	EncoderProfileCoreClipRepair

	// EncoderProfileCoreFast is an opt-in low-latency/high-density profile. It
	// keeps the normal 10-byte G.729 payload shape and Core's broad search
	// structure, but uses a smaller fixed-codebook focused-search budget and the
	// standard-width gain-preselect center. It is not the product default and is
	// not part of the decoder exact or encoder quality-default claims.
	EncoderProfileCoreFast
)

const defaultEncoderProfile = EncoderProfileCore

// NewEncoder returns an Encoder in initial state using the current product
// default profile.
func NewEncoder() *Encoder {
	return NewEncoderWithProfile(defaultEncoderProfile)
}

// NewEncoderWithProfile returns an Encoder in initial state using the selected
// encoder search profile.
func NewEncoderWithProfile(profile EncoderProfile) *Encoder {
	profile = normalizeEncoderProfile(profile)
	e := &Encoder{
		profile:       profile,
		qualityTuning: encoderQualityTuningForProfile(profile),
	}
	e.initState()
	return e
}

func normalizeEncoderProfile(profile EncoderProfile) EncoderProfile {
	switch profile {
	case EncoderProfileCore, EncoderProfileQuality, EncoderProfileQualityAnnexALSP, EncoderProfileQualityClean, EncoderProfileQualityCleanSNR, EncoderProfileQualityCleanSmooth, EncoderProfileQualityCleanVoiced, EncoderProfileQualityCleanDegrit, EncoderProfileQualityCleanHarmonic, EncoderProfileQualityCleanHarmonicStrong, EncoderProfileQualityCleanHarmonicDeep, EncoderProfileQualityCleanFCBRerank, EncoderProfileQualityPESQ, EncoderProfileQualityPESQDegrit, EncoderProfileCoreClipRepair, EncoderProfileCoreFast:
		return profile
	default:
		return defaultEncoderProfile
	}
}

func (e *Encoder) initState() {
	lsp.InitFreqPrev(&e.freqPrev)
	lsp.InitLSPOld(&e.lspOld)
	for i := range e.pastQuaEn {
		e.pastQuaEn[i] = gain.PastErrorsDefault
	}
}

// Reset returns the Encoder codec state to initial state and clears any
// buffered streaming tail. It reuses the existing memory and preserves the
// streaming sink configured by NewStreamingEncoder, if any.
func (e *Encoder) Reset() {
	if e == nil {
		return
	}
	sink := e.streamSink
	profile := e.profile
	qualityTuning := e.qualityTuning
	*e = Encoder{
		profile:       normalizeEncoderProfile(profile),
		qualityTuning: qualityTuning,
	}
	e.streamSink = sink
	e.initState()
}

// LSPReuseCount returns the running tally of frames where the
// FIX-3-B anti-palindromic LP guard fired (LPToLSP returned
// ErrLPCNonStable → previous-frame LSP reuse). Diagnostic-only;
// not part of the encoded bitstream. See §3.2.6 / §3.2.3 cite in
// lpcStep.
func (e *Encoder) LSPReuseCount() uint64 {
	if e == nil {
		return 0
	}
	return e.lspReuseCount
}

// EncodeFrame consumes exactly FrameSamples samples and writes exactly
// FrameBytes bytes to out. Internal state is retained across calls.
//
// Phase 2f API-1 wiring (plan §6 Task API-1):
//
//  1. lpcStep(pcm)            — §3.2 LP analysis + LSP VQ → l0..l3,
//     aQ12Latest, aHatSF1/2, oldSpeech slide.
//  2. openloopStep()          — §A.3.3/A.3.4 weighted speech + open-loop
//     pitch → tOp.
//  3. closedloopStep(0)       — §A.3.5–A.3.10 subframe 1 → p1, p0; calls
//     fcbStep(0) internally → s1, c1, ga1, gb1.
//  4. closedloopStep(1)       — subframe 2 → p2; calls fcbStep(1)
//     internally → s2, c2, ga2, gb2.
//  5. buildBitstreamFrame     — composes the 15 per-frame indices into
//     a stack-allocated bitstream.Frame.
//  6. bitstream.Pack          — emits the canonical 10-byte G.729
//     frame per §4.2.1 + Table 8.
//
// I3 / I4: per-frame state is mutated exactly once per call by the
// step methods; no allocation on the hot path (the bitstream.Frame
// value is stack-resident).
func (e *Encoder) EncodeFrame(pcm []int16, out []byte) error {
	if e == nil {
		return ErrNilEncoder
	}
	if len(pcm) != FrameSamples {
		return ErrShortPCM
	}
	if len(out) < FrameBytes {
		return ErrShortOutput
	}

	if _, err := e.lpcStep(pcm); err != nil {
		return err
	}
	_ = e.openloopStep()
	_, _ = e.closedloopStep(0)
	_, _ = e.closedloopStep(1)

	var bsFrame bitstream.Frame
	e.buildBitstreamFrame(&bsFrame)
	return bitstream.Pack(&bsFrame, out)
}
