package main

// Кодек G.711: µ-law (PCMU, payload 0) и A-law (PCMA, payload 8).

var ulawTable, alawTable [256]int16

func init() {
	for i := 0; i < 256; i++ {
		u := ^byte(i)
		t := ((int(u&0x0f) << 3) + 0x84) << ((u & 0x70) >> 4)
		if u&0x80 != 0 {
			ulawTable[i] = int16(0x84 - t)
		} else {
			ulawTable[i] = int16(t - 0x84)
		}

		a := byte(i) ^ 0x55
		v := int(a&0x0f)<<4 + 8
		if seg := (a & 0x70) >> 4; seg > 0 {
			v = (v + 0x100) << (seg - 1)
		}
		if a&0x80 == 0 {
			v = -v
		}
		alawTable[i] = int16(v)
	}
}

func decode(pt, b byte) int16 {
	if pt == 8 {
		return alawTable[b]
	}
	return ulawTable[b]
}

func encode(pt byte, s int16) byte {
	v := int(s)
	if pt == 8 {
		mask := byte(0xD5)
		if v < 0 {
			mask, v = 0x55, -v-1
		}
		seg := 0
		for seg < 7 && v > (0x100<<seg)-1 {
			seg++
		}
		shift := max(seg, 1) + 3
		return (byte(seg<<4) | byte((v>>shift)&0x0f)) ^ mask
	}
	mask := byte(0xFF)
	if v < 0 {
		mask, v = 0x7F, -v
	}
	v = min(v, 32635) + 0x84
	seg := 0
	for seg < 7 && v > (0x100<<seg)-1 {
		seg++
	}
	return (byte(seg<<4) | byte((v>>(seg+3))&0x0f)) ^ mask
}
