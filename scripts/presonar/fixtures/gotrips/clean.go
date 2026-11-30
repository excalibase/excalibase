package fixtures

func seven(a, b, c, d, e, f, g int) int { return a + b + c + d + e + f + g }

func twice() []string { return []string{"only-twice", "only-twice"} }

func sum(xs []int) int {
	n := 0
	for _, x := range xs {
		n += x
	}
	return n
}
