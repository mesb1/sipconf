package g729

import (
	"sipconf/g729/internal/fcb"
	"sipconf/g729/internal/fcbsearch"
	"sipconf/g729/internal/fixed"
	"sipconf/g729/internal/gainquant"
	"sipconf/g729/internal/lpc"
	"sipconf/g729/internal/pcm"
	"sipconf/g729/internal/pitch/closedloop"
	"sipconf/g729/internal/synth"
)

// fcbStep runs the §3.8 + §3.9 fixed-codebook search + gain
// quantization chain on one subframe, and commits the §A.3.10 eq. A.9
// excitation update (oldExc) and eq. A.10 weighted-error update
// (swMemErr). Per Phase 2d sub-plan §6.1 INT-0:
//
//  1. CB-1 AdjustedTarget  : x'(n) = x(n) − gp·y(n)        (§3.8.1 eq. 50)
//  2. CB-1 hSearch         : h′(n) with fixed-codebook pitch enh.
//     folded into search                                      (§3.8 eq. 49)
//  3. CB-1 CorrelationD    : d(n) = Σ x'(i)·h′(i−n)        (§3.8.1 eq. 52)
//  4. CB-3 SignsFromD      : signs[n], |d(n)|              (§3.8.1)
//  5. CB-2 PhiPrime        : φ′(i,j) from h′               (§3.8.1 eq. 56–57)
//  6. CB-2 focused/depth-first search: 4-pulse positions  (§3.8.1/A.3.8.1)
//  7. CB-4 BuildCode       : c[40] (Q13) + harmonic enh.   (§3.8 eq. 45–47)
//  8. CB-5 FilterCode      : z[40] (Q12) = c ⊛ h           (§3.9 eq. 64)
//  9. GQ-1 PredictedGcQ12  : g'c (Q12)                     (§3.9.1 eq. 71)
//  10. GQ-2 SearchConjugate: (ga, gb, ĝp Q14, γ̂c Q13)     (§3.9.2 eq. 73, 74)
//  11. GQ-3 Tame           : optional ĝp clamp             (§3.9.2 taming)
//  12. ENC-1 PackS / PackC : (S, C) bit fields             (§3.8.2 eq. 61, 62)
//  13. ENC-1 PackGains     : (GA, GB) bit fields           (§3.9.3)
//  14. eq. A.10 commit     : swMemErr[n−30] = sat(x(n) −
//     ĝp·y(n) − ĝc·z(n)) for n=30..39 (G729E.txt line 2211)
//  15. eq. A.9  commit     : shift oldExc left by SubframeLen and
//     append u(n) = sat(ĝp·v(n) + ĝc·c(n)) for n=0..39
//     (line 2202)
//  16. GQ-3 UpdatePastQuaEn: FIFO shift; new entry = 20·log10(γ̂_c) Q10
//     (§3.9.1 eq. 72)
//  17. prevGpQ14 ← ĝp ; prevTaming ← taming
//
// Q-format reconciliation: ĝp is Q14 and y/v are Q0. The fixed gain ĝc is
// reconstructed from γ̂c and g'c into the decoder-shared mantissa/exponent
// representation. applyGcToQ12 maps ĝc·z from z Q12 to a Q0 weighted-error
// contribution; synth.BuildExcitation maps ĝc·c from c Q13 to a Q0 excitation
// contribution using the same decoder-side arithmetic as the receive path.
// SearchConjugate's Eq. 63 cost uses the equivalent γ̂c·g'c Q12 value against
// z Q12, preserving the standard gain-search objective without storing ĝc in a
// saturated Word16.
//
// I3 (relaxed for per-subframe state): commits oldExc, swMemErr,
// pastQuaEn, prevGpQ14, prevTaming, and the per-subframe s*/c*/ga*/gb*
// output fields. I4: zero allocation — all scratch (xPrime, hSearch, d,
// signs, dAbs, phi, positions, c, z) lives on the stack.
func (e *Encoder) fcbStep(
	sub int,
	aHat *[lpc.LPCOrder + 1]int16,
	refSpeech *[closedloop.SubframeLen]int16,
	x, y, h, v *[closedloop.SubframeLen]int16,
	gpUnq int16,
) {
	const N = closedloop.SubframeLen

	// 1. CB-1: x'(n) = x(n) − gp·y(n).
	var xPrime [N]int16
	fcbsearch.AdjustedTarget(x, y, gpUnq, &xPrime)

	// intLag for harmonic enhancement: per §3.8 eq. 46/48, T is the
	// integer pitch lag of the current subframe; reuse the closed-loop
	// winner cached on the encoder.
	var intLag int16
	if sub == 0 {
		intLag = e.intT1
	} else {
		intLag = e.intT2
	}

	// §3.8 eq. 49 incorporates fixed-codebook pitch enhancement into
	// the search by applying the same β/T recursion to the impulse
	// response used for d(n) and phi. The final code vector is still
	// pitch-enhanced in BuildCode and filtered through the original h,
	// which is the equivalent synthesis path within the fixed-point
	// rounding bound pinned by the FCB FilterCode tests.
	hSearch := *h
	fcb.ApplyPitchEnhancement(&hSearch, int(intLag), fcb.ClampPitchGainForEnhancement(e.prevGpQ14))

	// 2. CB-1: d(n) = Σ x'(i)·h(i−n).
	var d [N]int32
	fcbsearch.CorrelationD(&xPrime, &hSearch, &d)

	// 3. CB-3: signs / |d|.
	var signs [N]int16
	var dAbs [N]int32
	fcbsearch.SignsFromD(&d, &signs, &dAbs)

	// 4. CB-2: φ′(i,j).  ~6.4 KB on stack.
	var phi [N][N]int32
	fcbsearch.PhiPrime(&hSearch, &signs, &phi)

	// 5. CB-2: depth-first 4-pulse search.
	var positions [4]int8
	var sumOut [2]int64
	if e.qualityFCBThresholdScanActive() || e.coreFCBThresholdScanEnabled() {
		limit := qualityFCBThresholdScanLimit
		if e.coreFCBThresholdScanEnabled() {
			limit = e.coreFCBThresholdScanLimit(sub)
		}
		entered := fcbsearch.SearchDepthFirstThresholdScanEntered(
			&dAbs, &phi, &positions, &sumOut,
			limit,
		)
		e.qualityFCBThresholdEntriesLast = entered
		e.qualityFCBThresholdEntriesFrame += entered
		if e.coreFCBThresholdScanEnabled() {
			e.recordCoreFCBThresholdEntries(entered)
		}
	} else {
		fcbsearch.SearchDepthFirst(&dAbs, &phi, &positions, &sumOut)
		e.qualityFCBThresholdEntriesLast = 0
	}
	if e.qualityFCBNoiseRerankEnabled() && aHat != nil && refSpeech != nil {
		tFrac := e.frac1
		if sub == 1 {
			tFrac = e.frac2
		}
		positions = e.qualityRerankFCBPositions(
			aHat, refSpeech, x, y, h,
			&signs, &dAbs, &phi,
			intLag, tFrac, positions,
		)
	}

	// 6. CB-4: c[40] with harmonic enhancement.
	var c [N]int16
	fcbsearch.BuildCode(&positions, &signs, intLag, e.prevGpQ14, &c)

	// 7. CB-5: z[40] = c ⊛ h (Q12).
	var z [N]int16
	fcbsearch.FilterCode(&c, h, &z)

	// 8. GQ-1: g'c (Q12, NOT saturated; see PredictedGcQ12 docstring)
	// and the predictor's log2 form for §3.9.2 eq. (74) reconstruction
	// in the native (mant Q14, exp) decoder representation per REF-1.
	// Use the pitch-enhanced fixed-codebook vector `c`: §4.1.4 constructs
	// c from the pulses and then applies eq. 48 before §4.1.5 gain decode,
	// so encoder local state must mirror the receiver rather than reusing
	// the sparse eq. 45 vector for gain prediction.
	useNativeGainSearch := e.qualityNativeGainSearchEnabled()
	useWideGainPredictor := e.coreGainPredictorPrecisionEnabled() ||
		!e.qualityHeuristicsEnabled() ||
		e.qualityWideGainPredictorEnabled() ||
		useNativeGainSearch
	gpcPredQ12 := gainquant.PredictedGcQ12(&e.pastQuaEn, &c)
	if useWideGainPredictor {
		gpcPredQ12 = gainquant.PredictedGcQ12Wide(&e.pastQuaEn, &c)
	}
	// Black-box gain-selection localization shows the unscaled local
	// search over-selects the fixed-codebook contribution. Apply the
	// bias only inside the search surface; reconstruction and predictor
	// update below continue to use the transmitted codebook pair exactly.
	xSearch := *x
	ySearch := *y
	gpcSearchQ12 := gpcPredQ12

	if e.qualityGainSearchBiasEnabled() {
		scaleGainSearchVector(&xSearch, qualityGainSearchTargetScaleNum, qualityGainSearchTargetScaleDen)
		scaleGainSearchVector(&ySearch, qualityGainSearchAdaptiveContributionScaleNum, qualityGainSearchAdaptiveContributionScaleDen)
		gpcSearchQ12 = scaleInt32RatioForGainSearch(
			gpcPredQ12,
			qualityGainSearchFixedContributionScaleNum,
			qualityGainSearchFixedContributionScaleDen,
		)
	}

	// 9. GQ-2: conjugate-codebook 2D VQ → (ga, gb, ĝp Q14, γ̂_c Q13).
	var gaPhys, gbPhys uint8
	var gpHatQ14 int16
	var gammaCQ13 int32
	if useNativeGainSearch {
		// Quality heuristic: evaluate all standard gain-index pairs using
		// the exact reconstructed-gain residual that will be committed below.
		// This keeps the payload standard-compatible but is not Annex A's
		// GA/GB preselect procedure, so Core deliberately leaves it disabled.
		gaPhys, gbPhys, gpHatQ14, gammaCQ13 = searchConjugateNativeGainWide(&e.pastQuaEn, &c, x, y, &z)
	} else if e.coreGainPreselectPrecisionEnabled() {
		gaPhys, gbPhys, gpHatQ14, gammaCQ13 = gainquant.SearchConjugatePreselectFloatCenter(&xSearch, &ySearch, &z, gpcSearchQ12)
	} else {
		gaPhys, gbPhys, gpHatQ14, gammaCQ13 = gainquant.SearchConjugate(&xSearch, &ySearch, &z, gpcSearchQ12)
	}

	// 10. GQ-3: taming (one-sided clamp on ĝp under predicted-overflow).
	gpTamed := gainquant.Tame(gpHatQ14, &e.oldExc)
	taming := gpTamed != gpHatQ14
	gpHatQ14 = gpTamed

	// 11. ENC-1: pack S, C.
	s := fcbsearch.PackS(&positions, &signs)
	cPacked := fcbsearch.PackC(&positions)

	// 12b. Reconstruct the chosen quantized g_c in the native
	// (mant Q14, exp) representation that mirrors gain.Decoder.Decode
	// bit-for-bit (REF-1 §2 / IMPL-3 step C). The §A.3.10 commits below
	// then use that same representation for swMemErr and oldExc commits,
	// eliminating the pre-IMPL-3 int16 collapse in `gcHatQ12` while
	// keeping encoder-side state aligned with decoder reconstruction.
	var gcMantQ14 int16
	var gcExp int8
	if useWideGainPredictor {
		_, gcMantQ14, gcExp = gainquant.ReconstructWide(&e.pastQuaEn, &c, gaPhys, gbPhys)
	} else {
		_, gcMantQ14, gcExp = gainquant.Reconstruct(&e.pastQuaEn, &c, gaPhys, gbPhys)
	}

	if e.qualityGainClipRepairEnabled() && aHat != nil && refSpeech != nil {
		tFrac := e.frac1
		if sub == 1 {
			tFrac = e.frac2
		}
		gaPhys, gbPhys, gpHatQ14, gammaCQ13, taming, gcMantQ14, gcExp = e.qualityRepairGainClip(
			aHat, refSpeech, intLag, tFrac, cPacked, s, &c, gaPhys, gbPhys, gpHatQ14, gammaCQ13, taming, gcMantQ14, gcExp,
		)
	}

	// 12. ENC-1: pack GA, GB (forward §3.9.3 imap).
	gaBits, gbBits := gainquant.PackGains(gaPhys, gbPhys)

	if sub == 0 {
		e.s1 = s
		e.c1 = cPacked
		e.ga1 = gaBits
		e.gb1 = gbBits
	} else {
		e.s2 = s
		e.c2 = cPacked
		e.ga2 = gaBits
		e.gb2 = gbBits
	}

	// 13. §A.3.10 eq. A.10 commit: swMemErr ← x − ĝp·y − ĝc·z.
	// Keep this commit in the same physical Q0 domain as x. y is Q0;
	// z is Q12 from FilterCode, so the fixed contribution uses the
	// Q12-sample variant of the same mantissa/exponent arithmetic used
	// by synth.BuildExcitation.
	for n := 30; n < N; n++ {
		gpY := applyGainQ14ToQ0(gpHatQ14, y[n])
		gcZ := applyGcToQ12(gcMantQ14, gcExp, z[n])
		e.swMemErr[n-30] = fixed.Saturate(int32(x[n]) - gpY - gcZ)
	}

	// 14. §A.3.10 eq. A.9 commit: shift oldExc left by N, append
	// u(n) = ĝp·v(n) + ĝc·c(n). Use the decoder-side excitation builder
	// directly so the encoder's adaptive-codebook memory follows the
	// same reconstructed excitation the receiver will synthesize.
	copy(e.oldExc[:len(e.oldExc)-N], e.oldExc[N:])
	base := len(e.oldExc) - N
	var uHat [N]int16
	synth.BuildExcitation(gpHatQ14, gcMantQ14, gcExp, v, &c, &uHat)
	copy(e.oldExc[base:], uHat[:])

	// 15. GQ-3 part B: pastQuaEn FIFO advance with γ̂_c (Q13). The
	// chosen γ̂_c is now returned directly by SearchConjugate (sum of
	// GBK1[ga][1] + GBK2[gb][1]); no inversion of the saturated ĝc is
	// required (replaces the pre-IMPL-3 recoverGammaCQ13 helper).
	gainquant.UpdatePastQuaEn(&e.pastQuaEn, gammaCQ13)

	// 16. Carry forward.
	e.prevGpQ14 = gpHatQ14
	e.prevTaming = taming
	if sub == 1 && e.qualityFCBClipCooldown > 0 {
		e.qualityFCBClipCooldown--
	}
}

func (e *Encoder) qualityRerankFCBPositions(
	aHat *[lpc.LPCOrder + 1]int16,
	refSpeech *[closedloop.SubframeLen]int16,
	x, y, h *[closedloop.SubframeLen]int16,
	signs *[closedloop.SubframeLen]int16,
	dAbs *[closedloop.SubframeLen]int32,
	phi *[closedloop.SubframeLen][closedloop.SubframeLen]int32,
	intLag int16,
	tFrac int8,
	current [4]int8,
) [4]int8 {
	ref := *refSpeech
	pcm.ScaleUpSat(ref[:], ref[:])

	initialState := encoderQualityDecodeState{
		gainDec: e.qualityGainDec,
		synth:   e.qualitySynth,
		pf:      e.qualityPostfilter,
		pastExc: e.qualityPastExc,
		prevGp:  e.qualityPrevGpQ14,
		hpX:     e.qualityHPX,
		hpY:     e.qualityHPY,
	}

	best := current
	bestScore := e.scoreFCBRerankPosition(initialState, aHat, &ref, x, y, h, signs, &best, intLag, tFrac)

	var top [fcbsearch.SearchTopKMax][4]int8
	topN := fcbsearch.SearchTopK(dAbs, phi, &top, qualityCleanFCBRerankTopK)
	for i := 0; i < topN; i++ {
		cand := top[i]
		score := e.scoreFCBRerankPosition(initialState, aHat, &ref, x, y, h, signs, &cand, intLag, tFrac)
		if encoderQualityFCBRerankScoreLess(score, bestScore) {
			best = cand
			bestScore = score
		}
	}
	return best
}

func (e *Encoder) scoreFCBRerankPosition(
	initialState encoderQualityDecodeState,
	aHat *[lpc.LPCOrder + 1]int16,
	ref *[closedloop.SubframeLen]int16,
	x, y, h *[closedloop.SubframeLen]int16,
	signs *[closedloop.SubframeLen]int16,
	positions *[4]int8,
	intLag int16,
	tFrac int8,
) encoderQualityOutputScore {
	var c [closedloop.SubframeLen]int16
	fcbsearch.BuildCode(positions, signs, intLag, e.prevGpQ14, &c)

	var z [closedloop.SubframeLen]int16
	fcbsearch.FilterCode(&c, h, &z)

	useNativeGainSearch := e.qualityNativeGainSearchEnabled()
	useWideGainPredictor := e.coreGainPredictorPrecisionEnabled() ||
		!e.qualityHeuristicsEnabled() ||
		e.qualityWideGainPredictorEnabled() ||
		useNativeGainSearch
	gpcPredQ12 := gainquant.PredictedGcQ12(&e.pastQuaEn, &c)
	if useWideGainPredictor {
		gpcPredQ12 = gainquant.PredictedGcQ12Wide(&e.pastQuaEn, &c)
	}

	xSearch := *x
	ySearch := *y
	gpcSearchQ12 := gpcPredQ12
	if e.qualityGainSearchBiasEnabled() {
		scaleGainSearchVector(&xSearch, qualityGainSearchTargetScaleNum, qualityGainSearchTargetScaleDen)
		scaleGainSearchVector(&ySearch, qualityGainSearchAdaptiveContributionScaleNum, qualityGainSearchAdaptiveContributionScaleDen)
		gpcSearchQ12 = scaleInt32RatioForGainSearch(
			gpcPredQ12,
			qualityGainSearchFixedContributionScaleNum,
			qualityGainSearchFixedContributionScaleDen,
		)
	}

	var gaPhys, gbPhys uint8
	if useNativeGainSearch {
		gaPhys, gbPhys, _, _ = searchConjugateNativeGainWide(&e.pastQuaEn, &c, x, y, &z)
	} else if e.coreGainPreselectPrecisionEnabled() {
		gaPhys, gbPhys, _, _ = gainquant.SearchConjugatePreselectFloatCenter(&xSearch, &ySearch, &z, gpcSearchQ12)
	} else {
		gaPhys, gbPhys, _, _ = gainquant.SearchConjugate(&xSearch, &ySearch, &z, gpcSearchQ12)
	}

	gaBits, gbBits := gainquant.PackGains(gaPhys, gbPhys)
	cPacked := fcbsearch.PackC(positions)
	sPacked := fcbsearch.PackS(positions, signs)
	_, out := simulateEncoderQualityDecodeOutput(initialState, aHat, int(intLag), int(tFrac), cPacked, sPacked, gaBits, gbBits)
	return scoreEncoderQualityOutput(out[:], ref[:], e.qualityGainClipRepairThreshold())
}

func encoderQualityFCBRerankScoreLess(candidate, best encoderQualityOutputScore) bool {
	if candidate.hardClip != best.hardClip {
		return candidate.hardClip < best.hardClip
	}
	if candidate.nearClip != best.nearClip {
		return candidate.nearClip < best.nearClip
	}
	if candidate.highMSE < best.highMSE &&
		candidate.mse*qualityCleanFCBRerankHighMSEBetterMSEToleranceDen <= best.mse*qualityCleanFCBRerankHighMSEBetterMSEToleranceNum {
		return true
	}
	if candidate.mse < best.mse &&
		candidate.highMSE*qualityCleanFCBRerankMSEBetterHighMSEToleranceDen <= best.highMSE*qualityCleanFCBRerankMSEBetterHighMSEToleranceNum {
		return true
	}
	return false
}
