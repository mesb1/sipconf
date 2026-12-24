package main

// FSK-модем ETSI ES 201 912 protocol 1: 1200 бод, 1 = 1300 Гц, 0 = 2100 Гц, 8N1.

import "math"

const (
	rate    = 8000.0
	baud    = 1200.0
	window  = 7
	perBit  = rate / baud
	minimum = 1500.0 // порог несущей (амплитуда)
)

// modem защищён мьютексом сервера.
type modem struct {
	tx     []int16
	frames chan []byte

	hist    [window]float64
	n       int
	last    bool
	inByte  bool
	clock   float64
	bit     int
	value   byte
	buf     []byte
	silence int
}

func newModem() *modem { return &modem{frames: make(chan []byte, 4)} }

// send ставит кадр в очередь: тип, длина, данные, контрольная сумма.
func (m *modem) send(kind byte, data []byte) {
	f := append([]byte{kind, byte(len(data))}, data...)
	var sum byte
	for _, b := range f {
		sum += b
	}
	f = append(f, -sum)

	var bits []bool
	mark := func(n int) {
		for ; n > 0; n-- {
			bits = append(bits, true)
		}
	}
	mark(80)
	for _, b := range f {
		bits = append(bits, false)
		for i := 0; i < 8; i++ {
			bits = append(bits, b>>i&1 == 1)
		}
		mark(1)
	}
	mark(10)

	phase, t := 0.0, 0.0
	for i := 0; i < len(bits); {
		freq := 2100.0
		if bits[i] {
			freq = 1300
		}
		phase += 2 * math.Pi * freq / rate
		m.tx = append(m.tx, int16(8000*math.Sin(phase)))
		if t++; t >= perBit {
			t -= perBit
			i++
		}
	}
	m.buf, m.inByte = nil, false
}

func (m *modem) next() int16 {
	if len(m.tx) == 0 {
		return 0
	}
	v := m.tx[0]
	m.tx = m.tx[1:]
	return v
}

func (m *modem) power(freq float64) float64 {
	var re, im float64
	for k := 0; k < window; k++ {
		x := m.hist[(m.n+k)%window]
		a := 2 * math.Pi * freq * float64(k) / rate
		re += x * math.Cos(a)
		im += x * math.Sin(a)
	}
	return re*re + im*im
}

func (m *modem) receive(s int16) {
	if len(m.tx) > 0 { // протокол полудуплексный
		return
	}
	m.hist[m.n%window] = float64(s)
	m.n = (m.n + 1) % window
	p1, p0 := m.power(1300), m.power(2100)
	limit := minimum * window / 2
	if p1+p0 < limit*limit {
		if m.silence++; m.silence > 80 {
			m.buf, m.inByte, m.last = nil, false, false
		}
		return
	}
	m.silence = 0
	bit := p1 > p0
	if !m.inByte {
		if m.last && !bit { // начало стартового бита
			m.inByte, m.bit, m.value, m.clock = true, 0, 0, perBit/2
		}
		m.last = bit
		return
	}
	m.last = bit
	if m.clock--; m.clock > 0 {
		return
	}
	m.clock += perBit
	switch {
	case m.bit == 0 && bit: // ложный старт
		m.inByte = false
		return
	case m.bit >= 1 && m.bit <= 8:
		if bit {
			m.value |= 1 << (m.bit - 1)
		}
	case m.bit == 9:
		m.inByte = false
		if bit {
			m.push(m.value)
		} else {
			m.buf = nil
		}
	}
	m.bit++
}

func (m *modem) push(b byte) {
	if len(m.buf) == 0 && (b < 0x91 || b > 0x96) {
		return
	}
	m.buf = append(m.buf, b)
	if len(m.buf) < 2 || len(m.buf) < int(m.buf[1])+3 {
		return
	}
	var sum byte
	for _, x := range m.buf {
		sum += x
	}
	if sum == 0 {
		select {
		case m.frames <- m.buf[:len(m.buf)-1]:
		default:
		}
	}
	m.buf = nil
}
