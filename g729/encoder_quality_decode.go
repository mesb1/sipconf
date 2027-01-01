package g729

import (
	"sipconf/g729/internal/fcb"
	"sipconf/g729/internal/fixed"
	"sipconf/g729/internal/gain"
	"sipconf/g729/internal/lpc"
	"sipconf/g729/internal/pcm"
	pitchcore "sipconf/g729/internal/pitch"
	"sipconf/g729/internal/pitch/closedloop"
	"sipconf/g729/internal/postfilter"
	"sipconf/g729/internal/synth"
)

type encoderQualityDecodeState struct {
	gainDec gain.Decoder
	synth   synth.Synthesizer
	pf      postfilter.Postfilter
	pastExc [153]int16
	prevGp  int16
	hpX     [2]int16
	hpY     [2]int32
}

type encoderQualityOutputScore struct {
	hardClip int
	nearClip int
	peak     int
	mse      int64
	highMSE  int64
}

func simulateEncoderQualityDecodeOutput(
	state encoderQualityDecodeState,
	aHat *[lpc.LPCOrder + 1]int16,
	intLag int,
	tFrac int,
	cPacked uint16,
	sPacked uint8,
	gaBits uint8,
	gbBits uint8,
) (encoderQualityDecodeState, [closedloop.SubframeLen]int16) {
	var v [closedloop.SubframeLen]int16
	pitchcore.AdaptiveCodebook(intLag, tFrac, state.pastExc[:], &v)

	var c [closedloop.SubframeLen]int16
	betaQ14 := fcb.ClampPitchGainForEnhancement(state.prevGp)
	fcb.Decode(fcb.Indices{Positions: cPacked, Signs: sPacked}, intLag, betaQ14, &c)

	gainTaps := state.gainDec.DecodeWithFullTaps(gain.Indices{GA: gaBits, GB: gbBits}, &c)

	var u [closedloop.SubframeLen]int16
	synth.BuildExcitation(gainTaps.GpQ14Final, gainTaps.GcMantQ14, gainTaps.GcExp, &v, &c, &u)

	var s [closedloop.SubframeLen]int16
	state.synth.Filter(aHat, &u, &s)

	var sPf [closedloop.SubframeLen]int16
	state.pf.Filter(aHat, intLag, &s, &sPf)

	var hp [closedloop.SubframeLen]int16
	encoderQualityHPFilter(&state.hpX, &state.hpY, &sPf, hp[:])

	out := hp
	pcm.ScaleUpSat(out[:], out[:])

	copy(state.pastExc[:len(state.pastExc)-closedloop.SubframeLen], state.pastExc[closedloop.SubframeLen:])
	copy(state.pastExc[len(state.pastExc)-closedloop.SubframeLen:], u[:])
	state.prevGp = gainTaps.GpQ14Final
	return state, out
}

func scoreEncoderQualityOutput(out []int16, ref []int16, threshold int) encoderQualityOutputScore {
	var score encoderQualityOutputScore
	var sum int64
	var highSum int64
	limit := len(out)
	if len(ref) < limit {
		limit = len(ref)
	}
	var prevErr int64
	for i := 0; i < limit; i++ {
		v := int(out[i])
		if v < 0 {
			v = -v
		}
		if v > score.peak {
			score.peak = v
		}
		if v >= threshold {
			score.nearClip++
		}
		if v >= 32767 {
			score.hardClip++
		}
		diff := int64(int(out[i]) - int(ref[i]))
		sum += diff * diff
		if i > 0 {
			high := diff - prevErr
			highSum += high * high
		}
		prevErr = diff
	}
	if limit == 0 {
		score.mse = 1<<63 - 1
		score.highMSE = 1<<63 - 1
	} else {
		score.mse = sum / int64(limit)
		if limit > 1 {
			score.highMSE = highSum / int64(limit-1)
		}
	}
	return score
}

func encoderQualityMSERepairScoreLess(
	candidate, best encoderQualityOutputScore,
	highAware bool,
	highMSEBetterMSEToleranceNum, highMSEBetterMSEToleranceDen int64,
	mseBetterHighMSEToleranceNum, mseBetterHighMSEToleranceDen int64,
) bool {
	if !highAware {
		return candidate.mse < best.mse
	}
	if candidate.highMSE < best.highMSE &&
		candidate.mse*highMSEBetterMSEToleranceDen <= best.mse*highMSEBetterMSEToleranceNum {
		return true
	}
	if candidate.mse < best.mse &&
		candidate.highMSE*mseBetterHighMSEToleranceDen <= best.highMSE*mseBetterHighMSEToleranceNum {
		return true
	}
	return false
}

func encoderQualityOutputScoreLess(a encoderQualityOutputScore, b encoderQualityOutputScore) bool {
	if a.hardClip != b.hardClip {
		return a.hardClip < b.hardClip
	}
	if a.nearClip != b.nearClip {
		return a.nearClip < b.nearClip
	}
	if a.mse == b.mse && a.highMSE != b.highMSE {
		return a.highMSE < b.highMSE
	}
	return a.mse < b.mse
}

func encoderQualityHPFilter(hpX *[2]int16, hpY *[2]int32, in *[closedloop.SubframeLen]int16, out []int16) {
	const (
		hpB0Q13    = 7699
		hpB1Q13    = -15399
		hpB2Q13    = 7699
		hpNegA1Q12 = 7918
		hpA2Q13    = 7667
	)
	x1 := hpX[0]
	x2 := hpX[1]
	y1 := hpY[0]
	y2 := hpY[1]
	for n := 0; n < closedloop.SubframeLen; n++ {
		xn := in[n]
		ff := int32(hpB0Q13)*int32(xn) +
			int32(hpB1Q13)*int32(x1) +
			int32(hpB2Q13)*int32(x2)
		fb := int64(hpNegA1Q12) * int64(y1)
		fb >>= 12
		fb -= (int64(hpA2Q13) * int64(y2)) >> 13
		acc := int64(ff) + fb
		yn := qualityRoundShift64(acc, 13)
		out[n] = fixed.Saturate(fixed.Word32(yn))
		x2 = x1
		x1 = xn
		y2 = y1
		y1 = int32(acc)
	}
	hpX[0] = x1
	hpX[1] = x2
	hpY[0] = y1
	hpY[1] = y2
}
