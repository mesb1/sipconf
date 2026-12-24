package main

// G.722, 64 кбит/с: 16 кГц звук, два поддиапазона с ADPCM (ITU-T G.722).

var (
	q6   = [30]int{0, 35, 72, 110, 150, 190, 233, 276, 323, 370, 422, 473, 530, 587, 650, 714, 786, 858, 940, 1023, 1121, 1219, 1339, 1458, 1612, 1765, 1980, 2195, 2557, 2919}
	wl   = [8]int{-60, -30, 58, 172, 334, 538, 1198, 3042}
	rl42 = [16]int{0, 7, 6, 5, 4, 3, 2, 1, 7, 6, 5, 4, 3, 2, 1, 0}
	ilb  = [32]int{2048, 2093, 2139, 2186, 2233, 2282, 2332, 2383, 2435, 2489, 2543, 2599, 2656, 2714, 2774, 2834, 2896, 2960, 3025, 3091, 3158, 3228, 3298, 3371, 3444, 3520, 3597, 3676, 3756, 3838, 3922, 4008}
	qm4  = [16]int{0, -20456, -12896, -8968, -6288, -4240, -2584, -1200, 20456, 12896, 8968, 6288, 4240, 2584, 1200, 0}
	qm2  = [4]int{-7408, -1616, 7408, 1616}
	qm6  = [64]int{-136, -136, -136, -136, -24808, -21904, -19008, -16704, -14984, -13512, -12280, -11192, -10232, -9360, -8576, -7856,
		-7192, -6576, -6000, -5456, -4944, -4464, -4008, -3576, -3168, -2776, -2400, -2032, -1688, -1360, -1040, -728,
		24808, 21904, 19008, 16704, 14984, 13512, 12280, 11192, 10232, 9360, 8576, 7856, 7192, 6576, 6000, 5456,
		4944, 4464, 4008, 3576, 3168, 2776, 2400, 2032, 1688, 1360, 1040, 728, 432, 136, -432, -136}
	qmf = [12]int{3, -11, 12, 32, -210, 951, 3876, -805, 362, -156, 53, -11}
)

type band struct {
	s, sz, nb, det int
	r, p, a        [3]int
	d, b           [7]int
}

type g722 struct {
	low, high band
	x         [24]int // линия задержки QMF
}

func newG722() *g722 { return &g722{low: band{det: 32}, high: band{det: 8}} }

func sat(v int) int { return max(-32768, min(32767, v)) }

// update — адаптация предсказателя (блок 4 стандарта).
func (b *band) update(d int) {
	r, p := sat(b.s+d), sat(b.sz+d)
	s0, s1, s2 := p>>15, b.p[1]>>15, b.p[2]>>15

	w := sat(b.a[1] << 2)
	if s0 == s1 {
		w = -w
	}
	w = min(w, 32767) >> 7
	if s0 == s2 {
		w += 128
	} else {
		w -= 128
	}
	a2 := max(-12288, min(12288, w+(b.a[2]*32512)>>15))

	a1 := -192
	if s0 == s1 {
		a1 = 192
	}
	a1 = sat(a1 + (b.a[1]*32640)>>15)
	lim := sat(15360 - a2)
	a1 = max(-lim, min(lim, a1))

	step := 128
	if d == 0 {
		step = 0
	}
	b.d[0] = d
	for i := 6; i > 0; i-- {
		w = -step
		if b.d[i]>>15 == d>>15 {
			w = step
		}
		b.b[i] = sat(w + (b.b[i]*32640)>>15)
		b.d[i] = b.d[i-1]
	}
	b.r[2], b.r[1] = b.r[1], r
	b.p[2], b.p[1] = b.p[1], p
	b.a[1], b.a[2] = a1, a2

	sp := sat((b.a[1]*sat(b.r[1]*2))>>15 + (b.a[2]*sat(b.r[2]*2))>>15)
	b.sz = 0
	for i := 6; i > 0; i-- {
		b.sz += (b.b[i] * sat(b.d[i]*2)) >> 15
	}
	b.sz = sat(b.sz)
	b.s = sat(sp + b.sz)
}

func scale(nb, base int) int {
	m := ilb[(nb>>6)&31]
	if n := base - (nb >> 11); n < 0 {
		return (m << -n) << 2
	} else {
		return (m >> n) << 2
	}
}

func (b *band) stepLow(i4 int) {
	d := (b.det * qm4[i4]) >> 15
	b.nb = max(0, min(18432, (b.nb*127)>>7+wl[rl42[i4]]))
	b.det = scale(b.nb, 8)
	b.update(d)
}

func (b *band) stepHigh(ih int) {
	d := (b.det * qm2[ih]) >> 15
	w := -214
	if ih&1 == 0 { // коды 0 и 2 — большой шаг
		w = 798
	}
	b.nb = max(0, min(22528, (b.nb*127)>>7+w))
	b.det = scale(b.nb, 10)
	b.update(d)
}

func (g *g722) filter(a, b int) (odd, even int) {
	copy(g.x[:], g.x[2:])
	g.x[22], g.x[23] = a, b
	for i := 0; i < 12; i++ {
		odd += g.x[2*i] * qmf[i]
		even += g.x[2*i+1] * qmf[11-i]
	}
	return
}

// encode: два отсчёта 16 кГц -> один байт.
func (g *g722) encode(s0, s1 int16) byte {
	odd, even := g.filter(int(s0), int(s1))
	xl, xh := (even+odd)>>14, (even-odd)>>14

	el := sat(xl - g.low.s)
	mag := el
	if el < 0 {
		mag = -(el + 1)
	}
	i := 1
	for i < 30 && mag >= (q6[i]*g.low.det)>>12 {
		i++
	}
	il := 62 - i // положительные: 61..32
	if el < 0 {
		if i <= 2 {
			il = 64 - i // 63, 62
		} else {
			il = 34 - i // 31..4
		}
	}
	g.low.stepLow(il >> 2)

	eh := sat(xh - g.high.s)
	mag = eh
	if eh < 0 {
		mag = -(eh + 1)
	}
	ih := 3
	if mag >= (564*g.high.det)>>12 {
		ih = 2
	}
	if eh < 0 {
		ih -= 2
	}
	g.high.stepHigh(ih)
	return byte(ih<<6 | il)
}

// decode: один байт -> два отсчёта 16 кГц.
func (g *g722) decode(code byte) (int16, int16) {
	il, ih := int(code&0x3f), int(code>>6)
	rl := max(-16384, min(16383, g.low.s+(g.low.det*qm6[il])>>15))
	rh := max(-16384, min(16383, g.high.s+(g.high.det*qm2[ih])>>15))
	g.low.stepLow(il >> 2)
	g.high.stepHigh(ih)
	odd, even := g.filter(rl+rh, rl-rh)
	return int16(sat(even >> 11)), int16(sat(odd >> 11))
}
