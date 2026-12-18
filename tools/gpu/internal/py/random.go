package py

import (
	"math"
	"math/big"
)

// Random is Python's random.Random (the Mersenne Twister MT19937 of CPython's _random module) seeded with an int, so
// the seeded fixtures and texts are the Python's to the byte: random(), getrandbits, randint, randrange, choice,
// shuffle, sample, uniform and gauss follow Lib/random.py (3.12+).
type Random struct {
	state     [624]uint32
	index     int
	gaussNext *float64
}

// NewRandom is random.Random(seed) for a non-negative int seed.
func NewRandom(seed int64) *Random {
	r := &Random{}
	r.Seed(seed)
	return r
}

// Seed is random.seed(n) for an int: init_by_array over the 32-bit words of abs(n), least significant first.
func (r *Random) Seed(seed int64) {
	n := new(big.Int).Abs(big.NewInt(seed))
	var key []uint32
	mask := big.NewInt(0xffffffff)
	for n.Sign() > 0 {
		key = append(key, uint32(new(big.Int).And(n, mask).Uint64()))
		n.Rsh(n, 32)
	}
	if len(key) == 0 {
		key = []uint32{0}
	}
	r.initByArray(key)
	r.gaussNext = nil
}

func (r *Random) initGenrand(s uint32) {
	r.state[0] = s
	for i := 1; i < 624; i++ {
		r.state[i] = 1812433253*(r.state[i-1]^(r.state[i-1]>>30)) + uint32(i)
	}
	r.index = 624
}

func (r *Random) initByArray(key []uint32) {
	r.initGenrand(19650218)
	i, j := 1, 0
	k := 624
	if len(key) > k {
		k = len(key)
	}
	for ; k > 0; k-- {
		r.state[i] = (r.state[i] ^ ((r.state[i-1] ^ (r.state[i-1] >> 30)) * 1664525)) + key[j] + uint32(j)
		i++
		j++
		if i >= 624 {
			r.state[0] = r.state[623]
			i = 1
		}
		if j >= len(key) {
			j = 0
		}
	}
	for k = 623; k > 0; k-- {
		r.state[i] = (r.state[i] ^ ((r.state[i-1] ^ (r.state[i-1] >> 30)) * 1566083941)) - uint32(i)
		i++
		if i >= 624 {
			r.state[0] = r.state[623]
			i = 1
		}
	}
	r.state[0] = 0x80000000
}

func (r *Random) genrand() uint32 {
	const upper, lower, matrix = 0x80000000, 0x7fffffff, 0x9908b0df
	if r.index >= 624 {
		for kk := 0; kk < 624; kk++ {
			y := (r.state[kk] & upper) | (r.state[(kk+1)%624] & lower)
			next := r.state[(kk+397)%624] ^ (y >> 1)
			if y&1 != 0 {
				next ^= matrix
			}
			r.state[kk] = next
		}
		r.index = 0
	}
	y := r.state[r.index]
	r.index++
	y ^= y >> 11
	y ^= (y << 7) & 0x9d2c5680
	y ^= (y << 15) & 0xefc60000
	y ^= y >> 18
	return y
}

// Random is random.random(): a float in [0, 1) with 53 random bits.
func (r *Random) Random() float64 {
	a := r.genrand() >> 5
	b := r.genrand() >> 6
	return (float64(a)*67108864.0 + float64(b)) * (1.0 / 9007199254740992.0)
}

// GetRandBits is random.getrandbits(k) for 0 < k <= 63.
func (r *Random) GetRandBits(k int) uint64 {
	if k <= 32 {
		return uint64(r.genrand() >> (32 - k))
	}
	low := uint64(r.genrand())
	high := uint64(r.genrand() >> (64 - k))
	return high<<32 | low
}

// randBelow is random._randbelow_with_getrandbits(n), n > 0.
func (r *Random) randBelow(n int64) int64 {
	k := 0
	for v := n; v > 0; v >>= 1 {
		k++
	}
	value := int64(r.GetRandBits(k))
	for value >= n {
		value = int64(r.GetRandBits(k))
	}
	return value
}

// RandRange is random.randrange(start, stop).
func (r *Random) RandRange(start, stop int64) int64 {
	width := stop - start
	if width <= 0 {
		Raise("ValueError", "empty range in randrange(%d, %d)", start, stop)
	}
	return start + r.randBelow(width)
}

// RandInt is random.randint(a, b): a <= n <= b.
func (r *Random) RandInt(a, b int64) int64 { return r.RandRange(a, b+1) }

// Choice is random.choice(seq) as an index.
func (r *Random) Choice(n int) int {
	if n == 0 {
		Raise("IndexError", "Cannot choose from an empty sequence")
	}
	return int(r.randBelow(int64(n)))
}

// Shuffle is random.shuffle on n items, swap exchanging two of them.
func (r *Random) Shuffle(n int, swap func(i, j int)) {
	for i := n - 1; i > 0; i-- {
		j := int(r.randBelow(int64(i + 1)))
		swap(i, j)
	}
}

// Sample is random.sample(range(n), k): k distinct indexes in selection order.
func (r *Random) Sample(n, k int) []int {
	if k < 0 || k > n {
		Raise("ValueError", "Sample larger than population or is negative")
	}
	result := make([]int, k)
	setsize := 21
	if k > 5 {
		setsize += int(math.Pow(4, math.Ceil(math.Log(float64(k*3))/math.Log(4))))
	}
	if n <= setsize {
		pool := make([]int, n)
		for index := range pool {
			pool[index] = index
		}
		for i := 0; i < k; i++ {
			j := int(r.randBelow(int64(n - i)))
			result[i] = pool[j]
			pool[j] = pool[n-i-1]
		}
		return result
	}
	selected := map[int]bool{}
	for i := 0; i < k; i++ {
		j := int(r.randBelow(int64(n)))
		for selected[j] {
			j = int(r.randBelow(int64(n)))
		}
		selected[j] = true
		result[i] = j
	}
	return result
}

// Uniform is random.uniform(a, b).
func (r *Random) Uniform(a, b float64) float64 { return a + (b-a)*r.Random() }

// Gauss is random.gauss(mu, sigma) (Box-Muller, the second value kept for the next call).
func (r *Random) Gauss(mu, sigma float64) float64 {
	var z float64
	if r.gaussNext != nil {
		z = *r.gaussNext
		r.gaussNext = nil
	} else {
		x2pi := r.Random() * (2 * math.Pi)
		g2rad := math.Sqrt(-2.0 * math.Log(1.0-r.Random()))
		z = math.Cos(x2pi) * g2rad
		next := math.Sin(x2pi) * g2rad
		r.gaussNext = &next
	}
	return mu + z*sigma
}
