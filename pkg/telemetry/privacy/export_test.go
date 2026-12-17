package privacy

// LiteralCount exposes the number of literals a Scrubber holds to the external tests.
func LiteralCount(s *Scrubber) int { return len(s.literals) }
