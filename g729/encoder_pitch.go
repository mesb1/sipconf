package g729

import (
	"math"

	"sipconf/g729/internal/lpc"
	pitchcore "sipconf/g729/internal/pitch"
	"sipconf/g729/internal/pitch/closedloop"
)

const (
	closedLoopPitchSearchHistory = closedloop.PitchMaxInt + pitchcore.Linter
	closedLoopPitchSearchLen     = closedLoopPitchSearchHistory + closedloop.SubframeLen
)

// closedloopStep runs ITU-T G.729 Annex A §A.3.5–§A.3.10 for one
// subframe and returns the selected (intLag, frac). Subframe 1 may return the
// P1 boundary codepoints (19,+1) or (85,-1); subframe 2 may return the P2
// boundary codepoints (tmin-1,+1) or (tmax+1,-1).
//
// Pre-condition: lpcStep + openloopStep have been called for the
// current frame, so e.aHatSF{1,2} carry the quantized Â and e.tOp
// carries the open-loop centre. Must be called twice per
// frame in order: closedloopStep(0) then closedloopStep(1). The
// subframe-1 winner is committed to e.intT1 so subframe-2's 10-lag
// P2 search window (closedloop.Subframe2Window) can centre on it
// per §4.1.3 (G729E.txt lines 1512–1523).
//
// Per-subframe pipeline:
//
//  1. r(n) = analysis filter Â(z) on s (§A.3.3 eq. A.3).
//  2. x(n) = target signal via 1/Â(z/γ) on r (§A.3.6 eq. cited;
//     closedloop.TargetSignal).
//  3. h(n) = impulse response of 1/Â(z/γ) (§A.3.5;
//     closedloop.ImpulseResponse).
//  4. xb(n) = backward filter of x against h (§A.3.7 eq. A.7;
//     closedloop.BackwardFilter).
//  5. intLag = closedloop.SearchInteger(xb, exc, centre, sub)
//     where centre = tOp for sub=0 and intT1 for sub=1.
//  6. refinedFrac = closedloop.RefineFractionSubframe{1,2}(...) per
//     §A.3.7 lines 2169–2170. T1 uses fractions in the lower region plus
//     P1 boundary codepoints; T2 is always fraction-capable by the P2 codebook.
//     The selected fraction is both transmitted and used by the
//     analysis-by-synthesis path so encoder state stays aligned with the
//     receiver's reconstructed adaptive-codebook vector.
//  7. v(n) = closedloop.AdaptiveVector(exc, intLag, transmittedFrac)
//     (§3.7.1 eq. 40).
//  8. (gp, y) = closedloop.GpAndY(x, v, h) (§3.7.3 eq. 43, 44).
//  9. P1/P0 (sub=0) or P2 (sub=1) packed via closedloop.EncodeP*
//     per §3.7.2.
//  10. Per-subframe state commit:
//     - fcbStep searches the fixed codebook and quantizes gains.
//     - swMemErr trail: ew(n) = x(n) − ĝp·y(n) − ĝc·z(n) for
//     n = 30..39 per §A.3.10 eq. A.10.
//     - oldExc shift-by-40 + append the full excitation
//     u(n) = ĝp·v(n) + ĝc·c(n) for n = 0..39 per eq. A.9.
//     - pastQuaEn, prevGpQ14, and prevTaming advance from the selected
//     gain candidate.
//     - lpResidualMemQ ← s(30..39) for the next subframe's r(n).
//
// Buffer convention (closedloop.SearchInteger / RefineFractionSubframe{1,2} /
// AdaptiveVector): exc is sized PitchMaxInt + pitch.Linter +
// SubframeLen = 193 samples; u(0) is anchored at
// exc[len − SubframeLen]. The past excitation u(−153..−1) occupies
// the leading 153 samples so the b30 FIR has real history for high-delay
// fractional candidates, including the P2 upper edge T_int=144, frac=-1;
// the trailing SubframeLen samples
// carry the LP-residual extension r(0..39) per §A.3.7 line 2161,
// supporting the short-pitch case k < SubframeLen.
//
// I3: swMemErr / lpResidualMemQ / oldExc / pastQuaEn are updated PER
// SUBFRAME (not per frame) because subframe-2's adaptive-codebook search and
// gain prediction must observe subframe-1's freshly committed state. The
// frame-level state (oldSpeech, freqPrev, lspDec internals) remains committed
// only at frame boundaries via lpcStep.
//
// I4: zero allocation. All scratch (r, x, h, xb, v, y, ew) lives on
// the stack as fixed-size arrays.
func (e *Encoder) closedloopStep(sub int) (intLag int16, frac int8) {
	var aHat *[lpc.LPCOrder + 1]int16
	if sub == 0 {
		aHat = &e.aHatSF1
	} else {
		aHat = &e.aHatSF2
	}

	// Core follows the encoded speech frame documented by openloopStep
	// (oldSpeech[120:200]). The quality profile keeps the earlier
	// black-box-localized window that improves waveform alignment while
	// retaining the existing LP/open-loop analysis path.
	sStart := 120 + 40*sub
	if e.qualityEarlyClosedLoopSpeechWindowEnabled() {
		sStart = 80 + 40*sub
	}
	sFrame := (*[40]int16)(e.oldSpeech[sStart : sStart+40])

	var r, x, h, xb [closedloop.SubframeLen]int16
	lpResidualSubframe(sFrame, aHat, &e.lpResidualMemQ, &r)
	closedloop.TargetSignal(aHat, &r, &e.swMemErr, &x)
	closedloop.ImpulseResponse(aHat, &h)
	closedloop.BackwardFilter(&x, &h, &xb)

	var centre int16
	if sub == 0 {
		centre = e.tOp
	} else {
		centre = e.intT1
	}

	var excSearch [closedLoopPitchSearchLen]int16
	excSlice := e.closedLoopExcitationSearch(&r, &excSearch)
	if e.qualityPitchCenterCandidateEnabled() {
		centre = e.qualityPitchCenterCandidate(&x, &h, excSlice, centre, sub)
	}
	if e.qualityNormalizedAdaptivePitchSearchEnabled() {
		intLag = e.searchPitchNormalizedAdaptive(&x, &h, excSlice, centre, sub)
		frac = e.refinePitchNormalizedAdaptive(&x, &h, excSlice, intLag, sub == 1 || intLag < 85, sub)
	} else {
		intLag, _ = closedloop.SearchInteger(&xb, excSlice, centre, sub)
		if sub == 1 {
			intLag, frac = closedloop.RefineFractionSubframe2(&xb, excSlice, intLag, e.intT1)
		} else {
			intLag, frac = closedloop.RefineFractionSubframe1(&xb, excSlice, intLag)
		}
	}

	if e.qualityPitchClipRepairEnabled() && e.qualityGainClipRepairEnabled() {
		return e.qualityRepairPitchClip(sub, aHat, sFrame, &x, &h, excSlice, intLag, frac)
	}

	e.commitClosedLoopPitch(sub, aHat, sFrame, &x, &h, excSlice, intLag, frac)
	return intLag, frac
}

func (e *Encoder) commitClosedLoopPitch(
	sub int,
	aHat *[lpc.LPCOrder + 1]int16,
	sFrame *[closedloop.SubframeLen]int16,
	x, h *[closedloop.SubframeLen]int16,
	exc []int16,
	intLag int16,
	frac int8,
) {
	var v, y [closedloop.SubframeLen]int16

	// Keep bitstream packing, local synthesis, gain search, FCB search,
	// and excitation-state commit on the same selected fractional delay.
	// Diverging here lets the encoder search against a state the receiver
	// will never reconstruct.
	e.adaptiveVectorForSynthesis(exc, intLag, frac, &v)
	gp := closedloop.GpAndY(x, &v, h, &y)

	if sub == 0 {
		e.intT1 = intLag
		e.frac1 = frac
		e.p1 = closedloop.EncodeP1(intLag, frac)
		e.p0 = closedloop.EncodeP0(e.p1)
	} else {
		tmin, _ := closedloop.Subframe2Window(e.intT1)
		e.intT2 = intLag
		e.frac2 = frac
		e.p2 = closedloop.EncodeP2(intLag, frac, tmin)
	}

	// §A.3.10 eq. A.9 / A.10 commit and FCB + gain quantization
	// driver per Phase 2d INT-0. fcbStep owns:
	//   - oldExc shift + append u(n) = ĝp·v(n) + ĝc·c(n) (eq. A.9)
	//   - swMemErr ← x(n) − ĝp·y(n) − ĝc·z(n) for n=30..39 (eq. A.10)
	//   - per-frame s/c/ga/gb output bits
	//   - pastQuaEn FIFO advance and prevGpQ14 / prevTaming carry
	e.fcbStep(sub, aHat, sFrame, x, &y, h, &v, gp)

	// Quantized-Â analysis-filter memory advance for next subframe.
	copy(e.lpResidualMemQ[:], sFrame[30:40])
}

func (e *Encoder) closedLoopExcitationSearch(
	residual *[closedloop.SubframeLen]int16,
	exc *[closedLoopPitchSearchLen]int16,
) []int16 {
	copy(exc[:closedLoopPitchSearchHistory],
		e.oldExc[len(e.oldExc)-closedLoopPitchSearchHistory:])
	copy(exc[closedLoopPitchSearchHistory:], residual[:])
	return exc[:]
}

type encoderPitchClipCandidate struct {
	intLag int16
	frac   int8
}

func (e *Encoder) qualityRepairPitchClip(
	sub int,
	aHat *[lpc.LPCOrder + 1]int16,
	sFrame *[closedloop.SubframeLen]int16,
	x, h *[closedloop.SubframeLen]int16,
	exc []int16,
	intLag int16,
	frac int8,
) (int16, int8) {
	bestEncoder := *e
	bestEncoder.commitClosedLoopPitch(sub, aHat, sFrame, x, h, exc, intLag, frac)
	bestScore := bestEncoder.qualityLastOutput
	baseScore := bestScore
	bestLag, bestFrac := intLag, frac

	if bestScore.nearClip > 0 || bestScore.peak >= qualityPitchClipRepairPeakThreshold {
		var candidates [18]encoderPitchClipCandidate
		count := qualityPitchClipCandidates(sub, e.intT1, intLag, frac, &candidates)
		for i := 0; i < count; i++ {
			cand := candidates[i]
			candEncoder := *e
			candEncoder.commitClosedLoopPitch(sub, aHat, sFrame, x, h, exc, cand.intLag, cand.frac)
			candScore := candEncoder.qualityLastOutput
			if qualityPitchClipOutputScoreLess(candScore, bestScore, baseScore) {
				bestEncoder = candEncoder
				bestScore = candScore
				bestLag, bestFrac = cand.intLag, cand.frac
			}
		}
	}

	*e = bestEncoder
	return bestLag, bestFrac
}

func qualityPitchClipOutputScoreLess(candidate, best, base encoderQualityOutputScore) bool {
	if base.hardClip > 0 || base.nearClip > 0 {
		return encoderQualityOutputScoreLess(candidate, best)
	}
	if candidate.peak >= base.peak {
		return false
	}
	if candidate.mse*100 > base.mse*117 {
		return false
	}
	if best.peak >= base.peak {
		return true
	}
	if candidate.mse != best.mse {
		return candidate.mse < best.mse
	}
	return candidate.peak < best.peak
}

func qualityPitchClipCandidates(
	sub int,
	intT1 int16,
	intLag int16,
	frac int8,
	out *[18]encoderPitchClipCandidate,
) int {
	count := 0
	add := func(lag int16, candFrac int8) {
		if lag == intLag && candFrac == frac {
			return
		}
		for i := 0; i < count; i++ {
			if out[i].intLag == lag && out[i].frac == candFrac {
				return
			}
		}
		if count < len(out) {
			out[count] = encoderPitchClipCandidate{intLag: lag, frac: candFrac}
			count++
		}
	}

	if sub == 0 {
		for dt := int16(-2); dt <= 2; dt++ {
			lag := intLag + dt
			for _, candFrac := range [...]int8{-1, 0, 1} {
				if !qualityPitchClipSubframe1CandidateRepresentable(lag, candFrac) {
					continue
				}
				p1 := closedloop.EncodeP1(lag, candFrac)
				rtLag, rtFrac := pitchcore.DecodeDelaySubframe1(p1)
				add(int16(rtLag), int8(rtFrac))
			}
		}
		return count
	}

	tmin, _ := closedloop.Subframe2Window(intT1)
	for dt := int16(-2); dt <= 2; dt++ {
		lag := intLag + dt
		for _, candFrac := range [...]int8{-1, 0, 1} {
			p2 := 3*(int(lag)-int(tmin)) + int(candFrac) + 2
			if p2 < 0 || p2 > 31 {
				continue
			}
			rtLag, rtFrac := pitchcore.DecodeDelaySubframe2(uint8(p2), int(intT1))
			add(int16(rtLag), int8(rtFrac))
		}
	}
	return count
}

func qualityPitchClipSubframe1CandidateRepresentable(intLag int16, frac int8) bool {
	if frac < -1 || frac > 1 {
		return false
	}
	if intLag == 19 {
		return frac == 1
	}
	if intLag >= 20 && intLag <= 84 {
		return true
	}
	if intLag == 85 {
		return frac <= 0
	}
	if intLag >= 86 && intLag <= closedloop.PitchMaxInt {
		return frac == 0
	}
	return false
}

func (e *Encoder) searchPitchNormalizedAdaptive(
	x, h *[closedloop.SubframeLen]int16,
	exc []int16,
	centre int16,
	sub int,
) int16 {
	kMin, kMax := closedLoopPitchSearchRangeWithHalfWindow(centre, sub, qualityNormalizedPitchSearchHalfWindow)
	bestLag := int16(kMin)
	bestScore := math.Inf(-1)
	for k := kMin; k <= kMax; k++ {
		score := e.normalizedAdaptivePitchScore(x, h, exc, int16(k), 0)
		if score > bestScore {
			bestScore = score
			bestLag = int16(k)
		}
	}
	if qualityNormalizedPitchHarmonicGuardRatio > 0 && sub == 0 && isHigherPitchMultipleCandidate(int(centre), int(bestLag)) {
		localMin, localMax := closedloop.Subframe1Window(centre)
		localLag := localMin
		localScore := math.Inf(-1)
		for k := int(localMin); k <= int(localMax); k++ {
			score := e.normalizedAdaptivePitchScore(x, h, exc, int16(k), 0)
			if score > localScore {
				localScore = score
				localLag = int16(k)
			}
		}
		if localScore > 0 && bestScore <= localScore*qualityNormalizedPitchHarmonicGuardRatio {
			bestLag = localLag
		}
	}
	return bestLag
}

func (e *Encoder) refinePitchNormalizedAdaptive(
	x, h *[closedloop.SubframeLen]int16,
	exc []int16,
	intLag int16,
	allowFrac bool,
	sub int,
) int8 {
	if !allowFrac {
		return 0
	}
	bestFrac := int8(-1)
	bestScore := e.normalizedAdaptivePitchScore(x, h, exc, intLag, -1)
	positiveScore := math.Inf(-1)
	for _, frac := range [2]int8{0, 1} {
		score := e.normalizedAdaptivePitchScore(x, h, exc, intLag, frac)
		if frac == 1 {
			positiveScore = score
		}
		if score > bestScore {
			bestScore = score
			bestFrac = frac
		}
	}
	if qualityNormalizedPitchShortPositiveFracRatio > 0 &&
		sub == 1 &&
		intLag < closedloop.SubframeLen &&
		bestFrac != 1 &&
		positiveScore > 0 &&
		positiveScore >= bestScore*qualityNormalizedPitchShortPositiveFracRatio {
		return 1
	}
	return bestFrac
}

func (e *Encoder) normalizedAdaptivePitchScore(
	x, h *[closedloop.SubframeLen]int16,
	exc []int16,
	intLag int16,
	frac int8,
) float64 {
	var v, y [closedloop.SubframeLen]int16
	e.adaptiveVectorForSynthesis(exc, intLag, frac, &v)
	closedloop.GpAndY(x, &v, h, &y)
	var corr, energy float64
	for n := 0; n < closedloop.SubframeLen; n++ {
		yn := float64(y[n])
		corr += float64(x[n]) * yn
		energy += yn * yn
	}
	if corr <= 0 || energy <= 0 {
		return math.Inf(-1)
	}
	return (corr * corr) / energy
}

func (e *Encoder) adaptiveVectorForSynthesis(
	exc []int16,
	intLag int16,
	frac int8,
	v *[closedloop.SubframeLen]int16,
) {
	// Annex A copies the LP residual into u(0..39) to simplify the
	// closed-loop pitch search. Once the transmitted delay is chosen, the
	// synthesis/gain/commit path must use the same adaptive-codebook vector
	// the decoder reconstructs; otherwise the encoder optimizes against an
	// unreachable receiver state. This matters not only for integer delays
	// shorter than 40, but also for fractional delays near the boundary where
	// b30 forward taps would otherwise read the residual-extension tail.
	if e.qualityResidualExtensionAdaptiveVectorEnabled() {
		closedloop.AdaptiveVector(exc, intLag, frac, v)
		return
	}
	pitchcore.AdaptiveCodebook(int(intLag), int(frac), e.oldExc[:], v)
}

func (e *Encoder) qualityPitchCenterCandidate(
	x, h *[closedloop.SubframeLen]int16,
	exc []int16,
	centre int16,
	sub int,
) int16 {
	if sub != 0 {
		return centre
	}
	fullT, fullScore := e.bestAdaptivePitchScoreInRange(x, h, exc, closedloop.PitchMinInt, closedloop.PitchMaxInt, sub)
	if !isPitchSubmultipleForCenter(int(centre), int(fullT)) &&
		!isLowerPitchCenterRescueCandidate(int(centre), int(fullT)) {
		return centre
	}
	kMin, kMax := closedLoopPitchSearchRangeWithHalfWindow(centre, sub, qualityNormalizedPitchSearchHalfWindow)
	_, windowScore := e.bestAdaptivePitchScoreInRange(x, h, exc, kMin, kMax, sub)
	if math.IsInf(fullScore, -1) || math.IsInf(windowScore, -1) || fullScore < windowScore*qualityPitchCenterFullSearchMinScoreRatio {
		return centre
	}
	return fullT
}

func isLowerPitchCenterRescueCandidate(centre, candidate int) bool {
	return candidate+20 <= centre
}

func isHigherPitchMultipleCandidate(centre, candidate int) bool {
	if centre <= 0 || candidate <= centre {
		return false
	}
	for multiple := 2; multiple <= 4; multiple++ {
		d := candidate - multiple*centre
		if d < 0 {
			d = -d
		}
		if d <= 4 {
			return true
		}
		if multiple*centre > candidate+4 {
			return false
		}
	}
	return false
}

func (e *Encoder) bestAdaptivePitchScoreInRange(
	x, h *[closedloop.SubframeLen]int16,
	exc []int16,
	kMin, kMax int,
	sub int,
) (int16, float64) {
	bestT := int16(kMin)
	bestScore := math.Inf(-1)
	for k := kMin; k <= kMax; k++ {
		fracs, n := pitchCandidateFractions(sub, int16(k))
		for i := 0; i < n; i++ {
			score := e.normalizedAdaptivePitchScore(x, h, exc, int16(k), fracs[i])
			if score > bestScore {
				bestScore = score
				bestT = int16(k)
			}
		}
	}
	return bestT, bestScore
}

func pitchCandidateFractions(sub int, intLag int16) ([3]int8, int) {
	if sub == 1 || intLag < 85 {
		return [3]int8{-1, 0, 1}, 3
	}
	return [3]int8{0, 0, 0}, 1
}

func isPitchSubmultipleForCenter(higher, lower int) bool {
	if lower <= 0 {
		return false
	}
	for k := 2; k <= 7; k++ {
		d := higher - k*lower
		if d < 0 {
			d = -d
		}
		if d <= 2 {
			return true
		}
		if k*lower > higher+2 {
			return false
		}
	}
	return false
}

func closedLoopPitchSearchRange(centre int16, sub int) (kMin, kMax int) {
	return closedLoopPitchSearchRangeWithHalfWindow(centre, sub, 3)
}

func closedLoopPitchSearchRangeWithHalfWindow(centre int16, sub int, halfWindow int) (kMin, kMax int) {
	if sub == 0 {
		if halfWindow <= 0 {
			halfWindow = 3
		}
		if halfWindow == 3 {
			tMin, tMax := closedloop.Subframe1Window(centre)
			return int(tMin), int(tMax)
		}
		kMin = int(centre) - halfWindow
		if kMin < closedloop.PitchMinInt {
			kMin = closedloop.PitchMinInt
		}
		kMax = int(centre) + halfWindow
		if kMax > closedloop.PitchMaxInt {
			kMax = closedloop.PitchMaxInt
		}
		return kMin, kMax
	}
	tMin, tMax := closedloop.Subframe2Window(centre)
	return int(tMin), int(tMax)
}
