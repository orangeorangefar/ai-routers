package biz

import (
	"context"
	"fmt"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/scopes"
)

type PromptProtectionPreviewInput struct {
	Pattern  string
	TestText string
	Settings *objects.PromptProtectionSettings
}

type PromptProtectionPreviewResult struct {
	Result   string
	HasMatch bool
}

func (svc *PromptProtectionRuleService) Preview(ctx context.Context, input PromptProtectionPreviewInput) (*PromptProtectionPreviewResult, error) {
	// regexp2 backtracks with no match timeout and every pattern stays in the global cache,
	// so only callers who can see the rules page may run arbitrary patterns.
	if err := authz.RequireScope(ctx, scopes.ScopeReadChannels); err != nil {
		return nil, err
	}

	if err := svc.ValidateSettings(input.Pattern, input.Settings); err != nil {
		return nil, err
	}

	re, err := getOrCompilePromptProtectionPattern(input.Pattern)
	if err != nil {
		return nil, fmt.Errorf("invalid regex pattern: %w", err)
	}

	hasMatch, err := re.MatchString(input.TestText)
	if err != nil {
		return nil, err
	}

	result := input.TestText
	if hasMatch && input.Settings.Action == objects.PromptProtectionActionMask {
		result, err = re.Replace(input.TestText, input.Settings.Replacement, -1, -1)
		if err != nil {
			return nil, err
		}
	}

	if hasMatch && input.Settings.Action == objects.PromptProtectionActionReject {
		result = string(objects.PromptProtectionActionReject)
	}

	return &PromptProtectionPreviewResult{
		Result:   result,
		HasMatch: hasMatch,
	}, nil
}
