package action

import (
	"errors"
	"math/big"
	"strconv"
	"strings"
)

const (
	maxExactNumberLength = 4096
	maxExactExponent     = 4096
	maxSchemaCount       = uint64(^uint(0) >> 1)
)

// checkNumberBudget assumes JSON syntax has already been checked.
func checkNumberBudget(text string) error {
	if len(text) > maxExactNumberLength {
		return limitError("JSON number exceeds exact arithmetic budget")
	}
	if index := strings.IndexAny(text, "eE"); index >= 0 {
		exponent, err := strconv.ParseInt(text[index+1:], 10, 32)
		if err != nil || exponent < -maxExactExponent || exponent > maxExactExponent {
			return limitError("JSON exponent exceeds exact arithmetic budget")
		}
	}
	return nil
}

func checkSchemaNumber(text string) error {
	if len(text) > maxExactNumberLength {
		return limitError("JSON number exceeds exact arithmetic budget")
	}
	if !validNumberSyntax(text) {
		return errors.New("schema bound must be a JSON number")
	}
	return checkNumberBudget(text)
}

// big.Rat also accepts fractions, hexadecimal and non-JSON decimal syntax.
// Check the lexeme before interpreting programmatically supplied bounds.
func validNumberSyntax(text string) bool {
	digits := func(i int) int {
		for i < len(text) && text[i] >= '0' && text[i] <= '9' {
			i++
		}
		return i
	}
	i := 0
	if len(text) > 0 && text[0] == '-' {
		i++
	}
	if i == len(text) {
		return false
	}
	if text[i] == '0' {
		i++
	} else {
		end := digits(i)
		if end == i {
			return false
		}
		i = end
	}
	if i < len(text) && text[i] == '.' {
		i++
		end := digits(i)
		if end == i {
			return false
		}
		i = end
	}
	if i < len(text) && (text[i] == 'e' || text[i] == 'E') {
		i++
		if i < len(text) && (text[i] == '+' || text[i] == '-') {
			i++
		}
		end := digits(i)
		if end == i {
			return false
		}
		i = end
	}
	return i == len(text)
}

func exactNumber(dst *big.Rat, text string) error {
	if _, ok := dst.SetString(text); !ok {
		return errors.New("unsupported exact JSON number")
	}
	return nil
}

// schemaCount accepts integral exponents and decimal spellings without rounding.
func schemaCount(text string) (uint64, error) {
	if n, err := strconv.ParseUint(text, 10, 64); err == nil {
		if n > maxSchemaCount {
			return 0, limitError("schema count exceeds platform integer range")
		}
		return n, nil
	}
	var count big.Rat
	if err := exactNumber(&count, text); err != nil || !count.IsInt() || count.Sign() < 0 {
		return 0, errors.New("schema count must be a nonnegative integer")
	}
	if !count.Num().IsUint64() || count.Num().Uint64() > maxSchemaCount {
		return 0, limitError("schema count exceeds platform integer range")
	}
	return count.Num().Uint64(), nil
}
