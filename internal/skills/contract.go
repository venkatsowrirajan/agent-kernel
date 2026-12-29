package skills

import (
	_ "embed"
	"fmt"
	"maps"
	"slices"
)

// ContractVersion is the version of the skills pack contract this kernel
// publishes (docs/pack-contract.md). Within a version the kernel only adds
// to the contract. A rename or a removal bumps it, and the kernel supports
// the version before its own too.
const ContractVersion = 1

// ContractSupports lists the contract versions this kernel reads packs
// for: its own and the one before, when there is one.
var ContractSupports = []int{ContractVersion}

// GraphSchema is the JSON Schema of the parts of registry.json ReadGraph
// reads, for graph version 1. With the contract's unique-key and
// integer-literal rules (skillstest.ValidateJSON), it accepts exactly the
// registries ReadGraph reads, except that those rules also refuse a
// repeated or fractional value under a key ReadGraph ignores.
//
//go:embed graph.schema.json
var GraphSchema []byte

// StartTriggers maps each start context to the graph entry triggers that
// stand for it: a skill whose entry.on names one starts runs in that
// context. dev.follow has one trigger per follow round kind. review has none:
// a review starts with the default done move of the lane's dev start skill.
// PackStarts reads a pack's start skills by these triggers, and Starts is
// the map for a pack with no graph.
var StartTriggers = map[string][]string{
	StartDev:      {"clear_change"},
	StartFollow:   {"pr_review_comments", "pr_ci_failure", "pr_conflict"},
	StartReview:   {},
	StartPRReport: {"pr_review"},
}

// RegistrySchema is the registry.json schema the contract describes.
const RegistrySchema = 1

// LegacyPlugins maps each role to its plugin in a pack with no roles.
func LegacyPlugins() map[string]string { return maps.Clone(legacyPlugins) }

// ReadContract is the contract version the pack cloned at dir is written
// for: its registry's contract, or 1 when it names none or has no
// registry. A version this kernel doesn't support is an error that names
// both.
func ReadContract(dir string) (int, error) {
	reg, _, err := readRegistry(dir)
	if err != nil {
		return 0, err
	}
	v := 1
	if reg.Contract != nil {
		v = *reg.Contract
	}
	if !slices.Contains(ContractSupports, v) {
		return v, fmt.Errorf("registry.json is written for contract %d, and this kernel supports contract %s",
			v, joinInts(ContractSupports))
	}
	return v, nil
}

func joinInts(ns []int) string {
	s := ""
	for i, n := range ns {
		if i > 0 {
			s += " and "
		}
		s += fmt.Sprint(n)
	}
	return s
}
