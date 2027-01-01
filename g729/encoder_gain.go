package g729

import (
	"sipconf/g729/internal/fixed"
	"sipconf/g729/internal/gainquant"
	"sipconf/g729/internal/lpc"
	"sipconf/g729/internal/pcm"
	"sipconf/g729/internal/pitch/closedloop"
	"sipconf/g729/internal/tables"
)

func searchConjugateNativeGainWide(past *[4]int16, c, x, y, z *[40]int16) (ga, gb uint8, gpQ14 int16, gammaCQ13 int32) {
	bestCost := int64(1<<63 - 1)
	for gai := uint8(0); gai < 8; gai++ {
		for gbi := uint8(0); gbi < 16; gbi++ {
			gp, gcMant, gcExp := gainquant.ReconstructWide(past, c, gai, gbi)
			cost := gainResidualEnergyCostQ0(x, y, z, gp, gcMant, gcExp)
			if cost < bestCost {
				bestCost = cost
				ga = gai
				gb = gbi
				gpQ14 = gp
				gammaCQ13 = int32(tables.GainGBK1[gai][1]) + int32(tables.GainGBK2[gbi][1])
			}
		}
	}
	return
}

func gainResidualEnergyCostQ0(x, y, z *[40]int16, gpQ14, gcMantQ14 int16, gcExp int8) int64 {
	const (
		maxInt64     = int64(1<<63 - 1)
		maxSqrtInt64 = int64(3037000499)
	)
	var sum int64
	for n := 0; n < 40; n++ {
		gpY := applyGainQ14ToQ0(gpQ14, y[n])
		gcZ := applyGcToQ12(gcMantQ14, gcExp, z[n])
		err := int64(int32(x[n]) - gpY - gcZ)
		if err < 0 {
			err = -err
		}
		if err > maxSqrtInt64 {
			return maxInt64
		}
		sq := err * err
		if sum > maxInt64-sq {
			return maxInt64
		}
		sum += sq
	}
	return sum
}

func (e *Encoder) qualityRepairGainClip(
	aHat *[lpc.LPCOrder + 1]int16,
	refSpeech *[closedloop.SubframeLen]int16,
	intLag int16,
	tFrac int8,
	cPacked uint16,
	sPacked uint8,
	encoderC *[closedloop.SubframeLen]int16,
	gaPhys uint8,
	gbPhys uint8,
	gpQ14 int16,
	gammaCQ13 int32,
	taming bool,
	gcMantQ14 int16,
	gcExp int8,
) (uint8, uint8, int16, int32, bool, int16, int8) {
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
	gaBits, gbBits := gainquant.PackGains(gaPhys, gbPhys)
	bestState, bestOut := simulateEncoderQualityDecodeOutput(initialState, aHat, int(intLag), int(tFrac), cPacked, sPacked, gaBits, gbBits)
	clipThreshold := e.qualityGainClipRepairThreshold()
	bestScore := scoreEncoderQualityOutput(bestOut[:], ref[:], clipThreshold)

	bestGA, bestGB := gaPhys, gbPhys
	bestGp := gpQ14
	bestGamma := gammaCQ13
	bestTaming := taming
	bestGcMant := gcMantQ14
	bestGcExp := gcExp

	searchThreshold := clipThreshold
	searchAll := bestScore.nearClip > 0
	mseRepair := false
	if !searchAll && e.qualityGainMSERepairEnabled() {
		searchThreshold = e.qualityGainMSERepairThreshold()
		bestScore = scoreEncoderQualityOutput(bestOut[:], ref[:], searchThreshold)
		searchAll = true
		mseRepair = true
	}

	if searchAll {
		useWideCandidate := e.qualityWideGainPredictorEnabled() || e.qualityNativeGainSearchEnabled()
		for ga := uint8(0); ga < 8; ga++ {
			for gb := uint8(0); gb < 16; gb++ {
				candGpRaw, candGamma := encoderGainCandidate(ga, gb)
				candGp := gainquant.Tame(candGpRaw, &e.oldExc)
				_, candGcMant, candGcExp := gainquant.Reconstruct(&e.pastQuaEn, encoderC, ga, gb)
				if useWideCandidate {
					_, candGcMant, candGcExp = gainquant.ReconstructWide(&e.pastQuaEn, encoderC, ga, gb)
				}
				candGABits, candGBBits := gainquant.PackGains(ga, gb)
				candState, candOut := simulateEncoderQualityDecodeOutput(initialState, aHat, int(intLag), int(tFrac), cPacked, sPacked, candGABits, candGBBits)
				candScore := scoreEncoderQualityOutput(candOut[:], ref[:], searchThreshold)
				better := encoderQualityOutputScoreLess(candScore, bestScore)
				if mseRepair {
					highBetterNum, highBetterDen := e.qualityGainNoiseRepairHighMSEBetterTolerance()
					mseBetterNum, mseBetterDen := e.qualityGainNoiseRepairMSEBetterTolerance()
					better = candScore.hardClip == 0 &&
						candScore.nearClip == 0 &&
						(bestScore.hardClip != 0 || bestScore.nearClip != 0 ||
							encoderQualityMSERepairScoreLess(candScore, bestScore, e.qualityGainNoiseRepairEnabled(),
								highBetterNum, highBetterDen, mseBetterNum, mseBetterDen))
					if !better && e.qualityGainPitchPreferenceEnabled() &&
						candScore.hardClip == 0 && candScore.nearClip == 0 &&
						bestScore.hardClip == 0 && bestScore.nearClip == 0 &&
						int32(candGp) >= int32(bestGp)+int32(qualityCleanVoicedGainPitchMinStepQ14) &&
						candScore.mse*qualityCleanVoicedGainPitchMSEToleranceDen <= bestScore.mse*qualityCleanVoicedGainPitchMSEToleranceNum &&
						candScore.highMSE*qualityCleanVoicedGainPitchHighMSEToleranceDen <= bestScore.highMSE*qualityCleanVoicedGainPitchHighMSEToleranceNum {
						better = true
					}
					if !better && e.qualityGainDegritPreferenceEnabled() &&
						candScore.hardClip == 0 && candScore.nearClip == 0 &&
						bestScore.hardClip == 0 && bestScore.nearClip == 0 &&
						int32(candGp) >= int32(bestGp) &&
						int32(candGamma)+qualityCleanDegritGammaDropMinQ13 <= int32(bestGamma) &&
						candScore.mse*qualityCleanDegritMSEToleranceDen <= bestScore.mse*qualityCleanDegritMSEToleranceNum &&
						candScore.highMSE*qualityCleanDegritHighMSEToleranceDen <= bestScore.highMSE*qualityCleanDegritHighMSEToleranceNum {
						better = true
					}
					if !better && e.qualityGainHarmonicPreferenceEnabled() {
						minGp, minStep, gammaDrop, mseNum, mseDen, highNum, highDen := e.qualityGainHarmonicPreferenceParams()
						if candScore.hardClip == 0 && candScore.nearClip == 0 &&
							bestScore.hardClip == 0 && bestScore.nearClip == 0 &&
							int32(candGp) >= minGp &&
							int32(candGp) >= int32(bestGp)+minStep &&
							int32(candGamma)+gammaDrop <= int32(bestGamma) &&
							candScore.mse*mseDen <= bestScore.mse*mseNum &&
							candScore.highMSE*highDen <= bestScore.highMSE*highNum {
							better = true
						}
					}
				}
				if better {
					bestScore = candScore
					bestState = candState
					bestOut = candOut
					bestGA, bestGB = ga, gb
					bestGp = candGp
					bestGamma = candGamma
					bestTaming = candGp != candGpRaw
					bestGcMant = candGcMant
					bestGcExp = candGcExp
				}
			}
		}
	}

	e.qualityLastOutput = scoreEncoderQualityOutput(bestOut[:], ref[:], clipThreshold)
	e.qualityGainDec = bestState.gainDec
	e.qualitySynth = bestState.synth
	e.qualityPostfilter = bestState.pf
	e.qualityPastExc = bestState.pastExc
	e.qualityPrevGpQ14 = bestState.prevGp
	e.qualityHPX = bestState.hpX
	e.qualityHPY = bestState.hpY
	return bestGA, bestGB, bestGp, bestGamma, bestTaming, bestGcMant, bestGcExp
}

func encoderGainCandidate(ga, gb uint8) (gpQ14 int16, gammaCQ13 int32) {
	gp := int32(tables.GainGBK1[ga][0]) + int32(tables.GainGBK2[gb][0])
	gamma := int32(tables.GainGBK1[ga][1]) + int32(tables.GainGBK2[gb][1])
	return int16(gp), gamma
}

func qualityRoundShift64(v int64, shift uint) int64 {
	if shift == 0 {
		return v
	}
	add := int64(1 << (shift - 1))
	if v >= 0 {
		return (v + add) >> shift
	}
	return -(((-v) + add) >> shift)
}

// mantExpToQ12 converts the native (mantissa Q14, exponent int8) g_c
// representation into a NON-saturated int32 Q12 value suitable for the
// §A.3.10 commit accumulators. Mirrors the decoder-side path used by
// synth.BuildExcitation: gc·c(n) at Q(14+exp+13)>>(15) = Q(12+exp);
// here we reduce to the sub-plan §3 chosen Q12 sample envelope.
//
// Math:
//
//	gcQ12 = (mant << 14) >> (14 - exp + 2)   for the canonical case
//	       = mant << exp / 4                (because mant is Q14, target Q12)
//	→ if exp ≥ 2:   mant << (exp - 2)
//	  if exp <  2:  mant >> (2 - exp)
//
// All shifts kept in int64 to absorb the rare exp ≥ 8 codebook entries
// (γ̂_c·g'c can run up to ≈160 ⇒ Q12 ≈ 655 360, fits in 20 bits) without
// the pre-IMPL-3 int16 saturation that biased the §A.3.10 commit.
func mantExpToQ12(mantQ14 int16, exp int8) int32 {
	if mantQ14 == 0 {
		return 0
	}
	shift := int(exp) - 2
	if shift >= 0 {
		v := int64(mantQ14) << uint(shift)
		if v > 0x7FFFFFFF {
			return 0x7FFFFFFF
		}
		if v < -0x80000000 {
			return -0x80000000
		}
		return int32(v)
	}
	return int32(int64(mantQ14) >> uint(-shift))
}

func applyGainQ14ToQ0(gainQ14 int16, sampleQ0 int16) int32 {
	prod := fixed.LMult(fixed.Word16(gainQ14), fixed.Word16(sampleQ0))
	return int32(fixed.Round(fixed.LShl(prod, 1)))
}

func applyGcToQ12(gcMantQ14 int16, gcExp int8, sampleQ12 int16) int32 {
	if gcMantQ14 == 0 || sampleQ12 == 0 {
		return 0
	}
	prod := fixed.LMult(fixed.Word16(gcMantQ14), fixed.Word16(sampleQ12))
	shiftR := 12 - int(gcExp)
	var scaled fixed.Word32
	if shiftR >= 0 {
		scaled = fixed.LShr(prod, fixed.Word16(shiftR))
	} else {
		scaled = fixed.LShl(prod, fixed.Word16(-shiftR))
	}
	return int32(fixed.Round(fixed.LShl(scaled, 1)))
}

func scaleInt32RatioForGainSearch(v int32, num, den int32) int32 {
	if den == 0 {
		return v
	}
	x := int64(v) * int64(num)
	if x >= 0 {
		x += int64(den) / 2
	} else {
		x -= int64(den) / 2
	}
	x /= int64(den)
	if x > 0x7fffffff {
		return 0x7fffffff
	}
	if x < -0x80000000 {
		return -0x80000000
	}
	return int32(x)
}

func scaleInt32ForGainSearch(v int32, factor int32) int32 {
	return scaleInt32RatioForGainSearch(v, factor, 1)
}

func scaleGainSearchVector(v *[closedloop.SubframeLen]int16, num, den int32) {
	if den == 0 {
		return
	}
	for i := range v {
		x := int64(v[i]) * int64(num)
		if x >= 0 {
			x += int64(den) / 2
		} else {
			x -= int64(den) / 2
		}
		v[i] = fixed.Saturate(int32(x / int64(den)))
	}
}
