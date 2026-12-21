//go:build !darwin

package saasci

import "context"

func standalonePlan(context.Context, external) (handoff, error) {
	return handoff{}, errServiceUnavailable
}

func macRunnerActive(context.Context, string, bool) (bool, error) {
	return false, errServiceUnavailable
}
