package g729

import (
	"sipconf/g729/internal/fcbsearch"
)

type encoderQualityTuning uint32

const (
	encoderTuningPitchCenterCandidate encoderQualityTuning = 1 << iota
	encoderTuningFCBThresholdScan
	encoderTuningGainSearchBias
	encoderTuningEarlyClosedLoopSpeechWindow
	encoderTuningNormalizedAdaptivePitchSearch
	encoderTuningResidualExtensionAdaptiveVector
	encoderTuningGainClipRepair
	encoderTuningGainMSERepair
	encoderTuningPitchClipRepair
	encoderTuningWideGainPredictor
	encoderTuningExpandedLSPSearch
	encoderTuningNativeGainSearch
	encoderTuningClippedInputOpenLoopRange2
	encoderTuningNormalizedOpenLoopSearch
	encoderTuningGainNoiseRepair
	encoderTuningFCBNoiseRerank

	encoderQualityTuningAll = encoderTuningNormalizedAdaptivePitchSearch |
		encoderTuningGainClipRepair |
		encoderTuningGainMSERepair |
		encoderTuningNativeGainSearch |
		encoderTuningExpandedLSPSearch |
		encoderTuningGainNoiseRepair
)

func encoderQualityTuningForProfile(profile EncoderProfile) encoderQualityTuning {
	switch profile {
	case EncoderProfileQuality:
		return encoderQualityTuningAll
	case EncoderProfileQualityAnnexALSP:
		return encoderQualityTuningAll &^ encoderTuningExpandedLSPSearch
	case EncoderProfileQualityCleanFCBRerank:
		return (encoderQualityTuningAll &^ encoderTuningNormalizedAdaptivePitchSearch) | encoderTuningFCBNoiseRerank
	case EncoderProfileQualityPESQ:
		return encoderTuningNativeGainSearch | encoderTuningGainClipRepair | encoderTuningFCBNoiseRerank
	case EncoderProfileQualityPESQDegrit:
		return encoderTuningNativeGainSearch | encoderTuningGainClipRepair | encoderTuningGainMSERepair | encoderTuningGainNoiseRepair | encoderTuningFCBNoiseRerank
	case EncoderProfileCoreClipRepair:
		return encoderTuningGainClipRepair
	case EncoderProfileQualityClean, EncoderProfileQualityCleanSNR, EncoderProfileQualityCleanSmooth, EncoderProfileQualityCleanVoiced, EncoderProfileQualityCleanDegrit, EncoderProfileQualityCleanHarmonic, EncoderProfileQualityCleanHarmonicStrong, EncoderProfileQualityCleanHarmonicDeep:
		return encoderQualityTuningAll &^ encoderTuningNormalizedAdaptivePitchSearch
	default:
		return 0
	}
}

func (e *Encoder) qualityHeuristicsEnabled() bool {
	return e.qualityTuning != 0
}

func (e *Encoder) qualityPitchCenterCandidateEnabled() bool {
	return e.qualityTuning&encoderTuningPitchCenterCandidate != 0
}

func (e *Encoder) qualityFCBThresholdScanEnabled() bool {
	return e.qualityTuning&encoderTuningFCBThresholdScan != 0
}

func (e *Encoder) qualityFCBThresholdScanActive() bool {
	return e.qualityFCBThresholdScanEnabled() && e.qualityFCBClipCooldown == 0
}

func (e *Encoder) coreSearchPolicyEnabled() bool {
	switch e.profile {
	case EncoderProfileCore, EncoderProfileCoreFast:
		return e.qualityTuning == 0
	case EncoderProfileCoreClipRepair:
		return e.qualityTuning == encoderTuningGainClipRepair
	default:
		return false
	}
}

func (e *Encoder) coreFCBThresholdScanEnabled() bool {
	return e.coreSearchPolicyEnabled()
}

func (e *Encoder) coreGainPreselectPrecisionEnabled() bool {
	return e.coreSearchPolicyEnabled() && e.profile != EncoderProfileCoreFast
}

func (e *Encoder) coreGainPredictorPrecisionEnabled() bool {
	return e.coreSearchPolicyEnabled()
}

func (e *Encoder) coreFCBThresholdScanFrameLimit() int {
	if e.profile == EncoderProfileCoreFast {
		return encoderCoreFastFCBThresholdScanFrameLimit
	}
	return fcbsearch.SearchThresholdScanDefaultLimit
}

func (e *Encoder) coreFCBThresholdScanLimit(sub int) int {
	limit := e.coreFCBThresholdEntriesRemaining
	if sub == 0 && limit > e.coreFCBThresholdScanSubframe0Limit() {
		return e.coreFCBThresholdScanSubframe0Limit()
	}
	return limit
}

func (e *Encoder) coreFCBThresholdScanSubframe0Limit() int {
	if e.profile == EncoderProfileCoreFast {
		return encoderCoreFastFCBThresholdScanSubframe0Limit
	}
	return encoderCoreFCBThresholdScanSubframe0Limit
}

func (e *Encoder) coreFastProfileEnabled() bool {
	return e.profile == EncoderProfileCoreFast
}

func (e *Encoder) coreFastFCBThresholdScanEnabled() bool {
	return e.coreFastProfileEnabled()
}

func (e *Encoder) recordCoreFCBThresholdEntries(entered int) {
	e.coreFCBThresholdEntriesRemaining -= entered
	if e.coreFCBThresholdEntriesRemaining < 0 {
		e.coreFCBThresholdEntriesRemaining = 0
	}
}

func (e *Encoder) qualityGainSearchBiasEnabled() bool {
	return e.qualityTuning&encoderTuningGainSearchBias != 0
}

func (e *Encoder) qualityEarlyClosedLoopSpeechWindowEnabled() bool {
	return e.qualityTuning&encoderTuningEarlyClosedLoopSpeechWindow != 0
}

func (e *Encoder) qualityNormalizedAdaptivePitchSearchEnabled() bool {
	return e.qualityTuning&encoderTuningNormalizedAdaptivePitchSearch != 0
}

func (e *Encoder) qualityResidualExtensionAdaptiveVectorEnabled() bool {
	return e.qualityTuning&encoderTuningResidualExtensionAdaptiveVector != 0
}

func (e *Encoder) qualityGainClipRepairEnabled() bool {
	return e.qualityTuning&encoderTuningGainClipRepair != 0
}

func (e *Encoder) qualityGainClipRepairThreshold() int {
	if e.profile == EncoderProfileCoreClipRepair {
		return qualityCoreClipGainRepairThreshold
	}
	return qualityGainClipRepairThreshold
}

func (e *Encoder) qualityGainMSERepairEnabled() bool {
	return e.qualityTuning&encoderTuningGainMSERepair != 0
}

func (e *Encoder) qualityGainMSERepairThreshold() int {
	switch e.profile {
	case EncoderProfileQualityClean, EncoderProfileQualityCleanSNR, EncoderProfileQualityCleanVoiced, EncoderProfileQualityCleanDegrit, EncoderProfileQualityCleanHarmonic, EncoderProfileQualityCleanHarmonicStrong, EncoderProfileQualityCleanHarmonicDeep, EncoderProfileQualityCleanFCBRerank:
		return qualityCleanGainMSERepairThreshold
	case EncoderProfileQualityCleanSmooth:
		return qualityCleanSmoothGainMSERepairThreshold
	}
	return qualityGainMSERepairThreshold
}

func (e *Encoder) qualityGainNoiseRepairHighMSEBetterTolerance() (num, den int64) {
	switch e.profile {
	case EncoderProfileQualityClean:
		return qualityCleanGainNoiseRepairHighMSEBetterMSEToleranceNum, qualityCleanGainNoiseRepairHighMSEBetterMSEToleranceDen
	case EncoderProfileQualityCleanSmooth:
		return qualityCleanSmoothGainNoiseRepairHighMSEBetterMSEToleranceNum, qualityCleanSmoothGainNoiseRepairHighMSEBetterMSEToleranceDen
	}
	return qualityGainNoiseRepairHighMSEBetterMSEToleranceNum, qualityGainNoiseRepairHighMSEBetterMSEToleranceDen
}

func (e *Encoder) qualityGainNoiseRepairMSEBetterTolerance() (num, den int64) {
	return qualityGainNoiseRepairMSEBetterHighMSEToleranceNum, qualityGainNoiseRepairMSEBetterHighMSEToleranceDen
}

func (e *Encoder) qualityGainPitchPreferenceEnabled() bool {
	return e.profile == EncoderProfileQualityCleanVoiced
}

func (e *Encoder) qualityGainDegritPreferenceEnabled() bool {
	return e.profile == EncoderProfileQualityCleanDegrit
}

func (e *Encoder) qualityGainHarmonicPreferenceEnabled() bool {
	return e.profile == EncoderProfileQualityCleanHarmonic ||
		e.profile == EncoderProfileQualityCleanHarmonicStrong ||
		e.profile == EncoderProfileQualityCleanHarmonicDeep
}

func (e *Encoder) qualityGainHarmonicPreferenceParams() (minGp, minStep, gammaDrop int32, mseNum, mseDen, highNum, highDen int64) {
	if e.profile == EncoderProfileQualityCleanHarmonicDeep {
		return qualityCleanHarmonicDeepGainPitchMinQ14,
			qualityCleanHarmonicDeepGainPitchMinStepQ14,
			qualityCleanHarmonicDeepGammaDropMinQ13,
			qualityCleanHarmonicDeepMSEToleranceNum,
			qualityCleanHarmonicDeepMSEToleranceDen,
			qualityCleanHarmonicDeepHighMSEToleranceNum,
			qualityCleanHarmonicDeepHighMSEToleranceDen
	}
	if e.profile == EncoderProfileQualityCleanHarmonicStrong {
		return qualityCleanHarmonicStrongGainPitchMinQ14,
			qualityCleanHarmonicStrongGainPitchMinStepQ14,
			qualityCleanHarmonicStrongGammaDropMinQ13,
			qualityCleanHarmonicStrongMSEToleranceNum,
			qualityCleanHarmonicStrongMSEToleranceDen,
			qualityCleanHarmonicStrongHighMSEToleranceNum,
			qualityCleanHarmonicStrongHighMSEToleranceDen
	}
	return qualityCleanHarmonicGainPitchMinQ14,
		qualityCleanHarmonicGainPitchMinStepQ14,
		qualityCleanHarmonicGammaDropMinQ13,
		qualityCleanHarmonicMSEToleranceNum,
		qualityCleanHarmonicMSEToleranceDen,
		qualityCleanHarmonicHighMSEToleranceNum,
		qualityCleanHarmonicHighMSEToleranceDen
}

func (e *Encoder) qualityFCBNoiseRerankEnabled() bool {
	return e.qualityTuning&encoderTuningFCBNoiseRerank != 0
}

func (e *Encoder) qualityGainNoiseRepairEnabled() bool {
	return e.qualityTuning&encoderTuningGainNoiseRepair != 0
}

func (e *Encoder) qualityPitchClipRepairEnabled() bool {
	return e.qualityTuning&encoderTuningPitchClipRepair != 0
}

func (e *Encoder) qualityWideGainPredictorEnabled() bool {
	return e.qualityTuning&encoderTuningWideGainPredictor != 0
}

func (e *Encoder) qualityExpandedLSPSearchEnabled() bool {
	return e.qualityTuning&encoderTuningExpandedLSPSearch != 0
}

func (e *Encoder) qualityNativeGainSearchEnabled() bool {
	return e.qualityTuning&encoderTuningNativeGainSearch != 0
}

func (e *Encoder) qualityClippedInputOpenLoopRange2Enabled() bool {
	return e.qualityTuning&encoderTuningClippedInputOpenLoopRange2 != 0
}

func (e *Encoder) qualityNormalizedOpenLoopSearchEnabled() bool {
	return e.qualityTuning&encoderTuningNormalizedOpenLoopSearch != 0
}

const (
	qualityGainSearchTargetScaleNum               int32 = 2
	qualityGainSearchTargetScaleDen               int32 = 5
	qualityGainSearchAdaptiveContributionScaleNum int32 = 3
	qualityGainSearchAdaptiveContributionScaleDen int32 = 1
	qualityGainSearchFixedContributionScaleNum    int32 = 4
	qualityGainSearchFixedContributionScaleDen    int32 = 3

	// Diagnostic target for the legacy zero-allocation gain-preselect center.
	// Core now uses a full-correlation float64 center solve; CoreFast keeps the
	// 14-bit default through gainquant.SearchConjugate.
	encoderCoreGainPreselectTargetBits uint = 24
)

// qualityNormalizedPitchSearchHalfWindow is a quality-profile search
// heuristic. Core/profile-spec pitch search keeps the Annex A ±3 window.
var qualityNormalizedPitchSearchHalfWindow = 60

// qualityFCBThresholdScanLimit is the quality-profile focused fixed-codebook
// search budget used when encoderTuningFCBThresholdScan is enabled. Annex A
// describes K3=0.4 thresholding with a maximum of 180 fourth-loop entries over
// two subframes; this product heuristic uses a more conservative per-subframe
// budget that reduced clipped output on black-box decode metrics.
var qualityFCBThresholdScanLimit = 60

// Near-clipped input can make the focused fixed-codebook threshold search pick
// pulse sets that decode hotter than the exhaustive C²/E winner. Temporarily
// falling back to exhaustive search keeps the payload standard-compatible while
// avoiding a sample-specific full-scale edge.
var qualityFCBClipThreshold = 32000
var qualityFCBClipCooldownFrames = 20

// encoderCoreFCBThresholdScanSubframe0Limit keeps the first subframe from
// consuming the whole §3.8.1 focused-search budget. The PDF fixes the maximum
// over two subframes at 180 and notes an average worst case of 90 per subframe;
// this conservative first-subframe guard preserves that frame cap while leaving
// the second subframe the remaining budget.
var encoderCoreFCBThresholdScanSubframe0Limit = fcbsearch.SearchThresholdScanDefaultLimit / 2

// EncoderProfileCoreFast keeps the focused fixed-codebook search but reduces
// the frame-level fourth-loop budget. This is a latency/density trade-off, not
// a conformance profile.
const (
	encoderCoreFastFCBThresholdScanFrameLimit     = fcbsearch.SearchThresholdScanDefaultLimit / 3
	encoderCoreFastFCBThresholdScanSubframe0Limit = encoderCoreFastFCBThresholdScanFrameLimit / 2
)

// qualityPitchCenterFullSearchMinScoreRatio is a diagnostic rescue
// threshold for replacing a high open-loop centre with a lower full-range
// pitch candidate. The default quality profile no longer enables this
// heuristic; diagnostics may opt in and sweep values without changing
// core/profile-spec search.
var qualityPitchCenterFullSearchMinScoreRatio = 1.75

// qualityNormalizedPitchHarmonicGuardRatio is a diagnostic-only threshold
// for preferring the centre-window pitch candidate over a doubled-period
// normalized-search winner. A value <= 0 disables the guard.
var qualityNormalizedPitchHarmonicGuardRatio = 0.0

// qualityNormalizedPitchShortPositiveFracRatio is a diagnostic-only threshold
// for preferring a +1/3 short-pitch fractional candidate in the quality
// normalized search when its score is close to the selected fraction. A value
// <= 0 disables the guard.
var qualityNormalizedPitchShortPositiveFracRatio = 0.0

// qualityOpenLoopClipThreshold and qualityOpenLoopClipCooldownFrames gate a
// quality-profile pitch-centre heuristic for hard-clipped input. Around clipped
// frames, the encoder may prefer the [40,79] open-loop range when its
// normalized score is close to the merged §A.3.4 winner. Core remains unchanged.
var qualityOpenLoopClipThreshold = 32700
var qualityOpenLoopClipCooldownFrames = 10

const (
	qualityOpenLoopRange2CloseNum int64 = 95
	qualityOpenLoopRange2CloseDen int64 = 100
)

// qualityGainClipRepairThreshold controls the quality-profile decoder-in-loop
// gain repair trigger. Keep this below hard clip so the repair has enough
// decoder-side headroom before FFmpeg/local output reaches saturation.
var qualityGainClipRepairThreshold = 32300

// qualityCoreClipGainRepairThreshold is deliberately lower because the Core
// local mirror can sit below the standard near-clip trigger while FFmpeg decode
// of the same payload reaches full-scale on user problem samples.
var qualityCoreClipGainRepairThreshold = 28000

// qualityGainMSERepairThreshold is stricter than the hard clip-repair
// trigger because this path can change otherwise non-clipping gain fields.
// Keep it below the near-clip threshold while leaving enough level headroom
// that the high-residual-aware candidate can improve voiced-frame roughness
// without trading it for full-scale FFmpeg/local decoder peaks.
var qualityGainMSERepairThreshold = 28000

const qualityCleanGainMSERepairThreshold = 26000
const qualityCleanSmoothGainMSERepairThreshold = 24000

const (
	qualityCleanGainNoiseRepairHighMSEBetterMSEToleranceNum       int64 = 110
	qualityCleanGainNoiseRepairHighMSEBetterMSEToleranceDen       int64 = 100
	qualityCleanSmoothGainNoiseRepairHighMSEBetterMSEToleranceNum int64 = 120
	qualityCleanSmoothGainNoiseRepairHighMSEBetterMSEToleranceDen int64 = 100
	qualityCleanVoicedGainPitchMSEToleranceNum                    int64 = 108
	qualityCleanVoicedGainPitchMSEToleranceDen                    int64 = 100
	qualityCleanVoicedGainPitchHighMSEToleranceNum                int64 = 108
	qualityCleanVoicedGainPitchHighMSEToleranceDen                int64 = 100
	qualityCleanVoicedGainPitchMinStepQ14                         int16 = 256
	qualityCleanDegritGammaDropMinQ13                             int32 = 256
	qualityCleanDegritMSEToleranceNum                             int64 = 110
	qualityCleanDegritMSEToleranceDen                             int64 = 100
	qualityCleanDegritHighMSEToleranceNum                         int64 = 108
	qualityCleanDegritHighMSEToleranceDen                         int64 = 100
	qualityCleanHarmonicGainPitchMinQ14                           int32 = 8192
	qualityCleanHarmonicGainPitchMinStepQ14                       int32 = 256
	qualityCleanHarmonicGammaDropMinQ13                           int32 = 256
	qualityCleanHarmonicMSEToleranceNum                           int64 = 112
	qualityCleanHarmonicMSEToleranceDen                           int64 = 100
	qualityCleanHarmonicHighMSEToleranceNum                       int64 = 110
	qualityCleanHarmonicHighMSEToleranceDen                       int64 = 100
	qualityCleanHarmonicStrongGainPitchMinQ14                     int32 = 8192
	qualityCleanHarmonicStrongGainPitchMinStepQ14                 int32 = 128
	qualityCleanHarmonicStrongGammaDropMinQ13                     int32 = 512
	qualityCleanHarmonicStrongMSEToleranceNum                     int64 = 118
	qualityCleanHarmonicStrongMSEToleranceDen                     int64 = 100
	qualityCleanHarmonicStrongHighMSEToleranceNum                 int64 = 115
	qualityCleanHarmonicStrongHighMSEToleranceDen                 int64 = 100
	qualityCleanHarmonicDeepGainPitchMinQ14                       int32 = 8192
	qualityCleanHarmonicDeepGainPitchMinStepQ14                   int32 = 0
	qualityCleanHarmonicDeepGammaDropMinQ13                       int32 = 768
	qualityCleanHarmonicDeepMSEToleranceNum                       int64 = 125
	qualityCleanHarmonicDeepMSEToleranceDen                       int64 = 100
	qualityCleanHarmonicDeepHighMSEToleranceNum                   int64 = 122
	qualityCleanHarmonicDeepHighMSEToleranceDen                   int64 = 100
	qualityCleanFCBRerankTopK                                     int   = 8
	qualityCleanFCBRerankHighMSEBetterMSEToleranceNum             int64 = 112
	qualityCleanFCBRerankHighMSEBetterMSEToleranceDen             int64 = 100
	qualityCleanFCBRerankMSEBetterHighMSEToleranceNum             int64 = 105
	qualityCleanFCBRerankMSEBetterHighMSEToleranceDen             int64 = 100
)

var (
	qualityGainNoiseRepairHighMSEBetterMSEToleranceNum int64 = 105
	qualityGainNoiseRepairHighMSEBetterMSEToleranceDen int64 = 100
	qualityGainNoiseRepairMSEBetterHighMSEToleranceNum int64 = 130
	qualityGainNoiseRepairMSEBetterHighMSEToleranceDen int64 = 100
)

// qualityPitchClipRepairPeakThreshold is a quality-profile decoder-in-loop
// pitch guard. Some black-box decoders clip before the local mirror reaches the
// gain-repair threshold, so high local peaks may rerank nearby pitch candidates
// if subframe MSE remains close to the original candidate.
var qualityPitchClipRepairPeakThreshold = 29500
