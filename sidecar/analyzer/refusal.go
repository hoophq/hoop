package analyzer

import (
	"errors"
	"fmt"
)

// RefusalError is a provider's answer that the model declined to classify
// the content. The evaluator counts it as Config.RefusalLevel.
type RefusalError struct {
	Provider string

	// Category is the provider's refusal category. Only Anthropic sends one.
	Category string

	// Detail names the provider field that reported the refusal. Never model
	// prose: a refusal message can quote the statement.
	Detail string
}

func (e *RefusalError) Error() string {
	msg := e.Provider + ": " + refusalText
	switch {
	case e.category() != "":
		return fmt.Sprintf("%s (category %q)", msg, e.category())
	case e.Detail != "":
		return msg + " (" + e.Detail + ")"
	}
	return msg
}

const (
	refusalText = "model refused to classify this statement"

	maxRefusalCategoryBytes = 64

	handoffRefused  = "the hand-off agent is not asked after a model refusal"
	approvalRefused = "the approval agent is not asked after a model refusal"
	rulesRefused    = "the model refused to classify the statement, so no AI rule applies"
)

// category is Category when it is a short identifier, else empty: it reaches
// the policy input, the trail and the client.
func (e *RefusalError) category() string {
	c := e.Category
	if c == "" || len(c) > maxRefusalCategoryBytes {
		return ""
	}
	for i := 0; i < len(c); i++ {
		if b := c[i]; (b < 'a' || b > 'z') && (b < '0' || b > '9') && b != '_' {
			return ""
		}
	}
	return c
}

// categoryValue is the category or null, never absent, so Rego reading it
// stays defined.
func (e *RefusalError) categoryValue() any {
	if c := e.category(); c != "" {
		return c
	}
	return nil
}

func refusalOf(err error) *RefusalError {
	var r *RefusalError
	if errors.As(err, &r) {
		return r
	}
	return nil
}

// refusalResult is the classification a refusal counts as. The title is
// fixed text, so the trail keeps it without a redactor.
func refusalResult(r *RefusalError, level RiskLevel) Result {
	title := "Model refused to classify this statement"
	if c := r.category(); c != "" {
		title += " (category: " + c + ")"
	}
	return Result{RiskLevel: level, Title: title, recordTitle: title, refusal: r}
}
