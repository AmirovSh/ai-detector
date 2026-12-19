// SPDX-License-Identifier: Apache-2.0
// SPDX-FileCopyrightText: Copyright contributors to the vLLM project

package main

import (
	"math"
	"math/bits"
)

const contextWidth = 4

type detection struct {
	Score           float64 `json:"score"`
	PValue          float64 `json:"p_value"`
	NumScoredTokens int     `json:"num_scored_tokens"`
	IsWatermarked   bool    `json:"is_watermarked"`
}

type detector struct {
	key       uint64
	threshold float64
}

func (d detector) detect(ids []uint32) detection {
	empty := ^uint32(0)
	context := [contextWidth]uint32{empty, empty, empty, empty}
	seen := make(map[[contextWidth]uint32]struct{}, len(ids))
	var score float64
	for _, id := range ids {
		if _, duplicate := seen[context]; !duplicate {
			seen[context] = struct{}{}
			score -= math.Log1p(-uniform(d.key, context, id))
		}
		context = [contextWidth]uint32{context[1], context[2], context[3], id}
	}
	p := gammaSurvival(score, len(seen))
	return detection{Score: score, PValue: p, NumScoredTokens: len(seen), IsWatermarked: p <= d.threshold}
}

// uniform matches the vLLM philox4x32-10-v1 counter layout and float32 conversion.
func uniform(key uint64, context [contextWidth]uint32, token uint32) float64 {
	key0, key1 := uint32(key), uint32(key>>32)
	state := philox([4]uint32{0x574d4358 ^ context[0], contextWidth ^ context[1], context[2], context[3]}, key0, key1)
	words := philox([4]uint32{token >> 2, state[0], state[1], state[2]}, key0^state[3], key1^0x574d544b)
	return float64(float32((float64(words[token&3]>>8) + 1) / (1<<24 + 1)))
}

func philox(counter [4]uint32, key0, key1 uint32) [4]uint32 {
	for round := 0; round < 10; round++ {
		hi0, lo0 := bits.Mul32(0xd2511f53, counter[0])
		hi1, lo1 := bits.Mul32(0xcd9e8d57, counter[2])
		counter = [4]uint32{hi1 ^ counter[1] ^ key0, lo1, hi0 ^ counter[3] ^ key1, lo0}
		key0 += 0x9e3779b9
		key1 += 0xbb67ae85
	}
	return counter
}

func gammaSurvival(score float64, shape int) float64 {
	if shape == 0 || score <= 0 {
		return 1
	}
	// Gamma(shape, 1) has a finite survival series at integer shape.
	logScore := math.Log(score)
	terms := make([]float64, shape)
	var largest float64
	for i := 1; i < shape; i++ {
		terms[i] = terms[i-1] + (logScore - math.Log(float64(i)))
		largest = max(largest, terms[i])
	}
	var sum float64
	for _, term := range terms {
		sum += math.Exp(term - largest)
	}
	return math.Exp(min(0, -score+(largest+math.Log(sum))))
}
