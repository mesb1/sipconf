package synth

import "sipconf/g729/internal/fixed"

// filterSubframe applies 1/A(z) to u, producing s, with the ITU §3.10
// two-pass saturation-recovery strategy.
//
// Pass 1: run the 40-sample LMult / LMsu / LShl / Round chain in fixed
// primitives, checking local saturation. If no overflow occurred,
// persist the output as-is.
//
// Pass 2 (on Overflow): scale the current excitation by 1/4 and re-run the
// synthesis filter with the original synthesis memory. The caller observes the
// scale shift and commits the scaled excitation to the adaptive-codebook
// history so the next subframe inherits the reference recovery state.
//
// The decoder is responsible for committing the scaled excitation history when
// this recovery path is taken.
func (synth *Synthesizer) filterSubframe(a *[11]int16, u, s *[40]int16) {
	synth.lastExcitationScaleShift = 0

	var work [50]int16
	copy(work[:10], synth.pastSynth[:])

	if !synth.onePass(a, u, &work) {
		copy(s[:], work[10:])
		copy(synth.pastSynth[:], work[40:])
		return
	}

	// Pass 2: scale current excitation by 1/4.
	synth.lastExcitationScaleShift = 2
	var work2 [50]int16
	copy(work2[:10], synth.pastSynth[:])
	var uScaled [40]int16
	for i, v := range u {
		uScaled[i] = int16(int32(v) >> 2)
	}
	_ = synth.onePass(a, &uScaled, &work2)

	copy(s[:], work2[10:])
	copy(synth.pastSynth[:], work2[40:])
}

// onePass runs the 40-sample direct-form 1/A(z) loop using fixed-point
// primitives. It detects saturation locally and returns true if any
// LMsu/LShl/Round step saturated (overflow). Writes outputs into work[10..49].
func (synth *Synthesizer) onePass(a *[11]int16, u *[40]int16, work *[50]int16) bool {
	var overflow bool
	for n := 0; n < 40; n++ {
		if u[n] == fixed.Min16 && a[0] == fixed.Min16 {
			overflow = true
		}
		lTemp := fixed.LMult(u[n], a[0])
		for i := 1; i <= 10; i++ {
			if a[i] == fixed.Min16 && work[10+n-i] == fixed.Min16 {
				overflow = true
			}
			prod := fixed.LMult(a[i], work[10+n-i])
			diff := int64(lTemp) - int64(prod)
			if diff > int64(fixed.Max32) || diff < int64(fixed.Min32) {
				overflow = true
			}
			lTemp = fixed.LSub(lTemp, prod)
		}
		shifted := int64(lTemp) << 3
		if shifted > int64(fixed.Max32) || shifted < int64(fixed.Min32) {
			overflow = true
		}
		lTemp = fixed.LShl(lTemp, 3)
		if int64(lTemp)+0x00008000 > int64(fixed.Max32) {
			overflow = true
		}
		work[10+n] = fixed.Round(lTemp)
	}
	return overflow
}
