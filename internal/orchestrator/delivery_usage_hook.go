package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/sdk/agent"

	"github.com/spawn08/chronos-code/internal/budget"
	"github.com/spawn08/chronos-code/internal/execution"
)

// Never reserve zero output for an otherwise unbounded, cost-capped request.
const cappedOutputTokens = 1024

// Recount the final messages (including attachments and tool call IDs), but
// reuse the schema size and provider calibration from request preflight.
func reservationInputTokens(event *hooks.Event, request *model.ChatRequest, modelID string) int {
	counter := guardTokenCounter{tokenCounterForEvent(event, modelID)}
	guard, _ := event.Metadata[guardBudgetMetadataKey].(map[string]any)
	schemas, _ := guard["schema_tokens"].(int)
	scale, _ := guard["token_scale"].(float64)
	tokens := counter.CountTokens(request.Messages) + schemas
	if scale > 1 {
		return int(math.Ceil(float64(tokens) * scale))
	}
	return tokens
}

type deliveryUsageHook struct{}

// deliveryBudgetHook holds both reservations behind one SDK hook boundary.
// Uninstrumented SDK retries are disabled by the worker-owned context.
type deliveryBudgetHook struct {
	session budgetHook
	usage   deliveryUsageHook
}

func (h deliveryBudgetHook) Before(ctx context.Context, event *hooks.Event) error {
	if lease, ok := execution.OperationLeaseFromContext(ctx); ok && lease.Lease.Delivery.MaxCostMicrodollars > 0 && event.Type == hooks.EventModelCallBefore {
		request, ok := event.Input.(*model.ChatRequest)
		if !ok || request == nil {
			return execution.ErrInvalidDelivery
		}
		if request.MaxTokens == 0 {
			request.MaxTokens = cappedOutputTokens
		}
	}
	if err := h.session.Before(ctx, event); err != nil {
		return err
	}
	if err := h.usage.Before(ctx, event); err != nil {
		if _, admitted := event.Metadata[sessionUsageAdmissionKey]; admitted {
			err = errors.Join(err, h.session.orchestrator.finishSessionUsage(h.session.withFallbackSession(ctx), event, sessionUsageRecord{}))
		}
		if reserved, ok := event.Metadata[budgetReservationMetadataKey].(budgetReservation); ok {
			delete(event.Metadata, budgetReservationMetadataKey)
			err = errors.Join(err, reserved.tracker.ReconcileUsage(reserved.id, model.Usage{}))
		}
		return err
	}
	return nil
}

func (h deliveryBudgetHook) After(ctx context.Context, event *hooks.Event) error {
	// Read the pinned rates before session reconciliation consumes them.
	// Always unwind both reservations, including when a task limit trips.
	err := errors.Join(recordTaskRound(ctx, event), h.usage.After(ctx, event), h.session.After(ctx, event))
	// Observers may write to a slow stream. Settle both reservations first.
	observe, _ := ctx.Value(modelUsageObserverKey{}).(func(string, model.Usage))
	if observe != nil && event.Type == hooks.EventModelCallAfter {
		req, _ := event.Input.(*model.ChatRequest)
		response, _ := event.Output.(*model.ChatResponse)
		if req != nil && budget.ReportedUsage(response) {
			observe(req.Model, response.Usage)
		}
	}
	return err
}

type modelUsageObserverKey struct{}

// WithModelUsageObserver reports provider usage, including billed failures
// and delegated calls. The observer must be safe for concurrent use.
func WithModelUsageObserver(ctx context.Context, observe func(string, model.Usage)) context.Context {
	return context.WithValue(ctx, modelUsageObserverKey{}, observe)
}

// sessionPrice preserves the admission decision across catalog refreshes.
// A standalone delivery hook has no session reservation and must look up rates.
func sessionPrice(event *hooks.Event) (price budget.ModelPrice, err error, admitted bool) {
	if reserved, ok := event.Metadata[budgetReservationMetadataKey].(budgetReservation); ok {
		price, err = reserved.tracker.ReservedPrice(reserved.id)
		return price, err, true
	}
	if _, ok := event.Metadata[budgetUnpricedMetadataKey].(budgetUnpriced); ok {
		return budget.ModelPrice{}, budget.ErrUnknownModel, true
	}
	return budget.ModelPrice{}, nil, false
}

func recordTaskRound(ctx context.Context, event *hooks.Event) error {
	runtime, ok := taskRuntimeFromContext(ctx)
	if !ok || event.Type != hooks.EventModelCallAfter {
		return nil
	}
	response, _ := event.Output.(*model.ChatResponse)
	if !budget.ReportedUsage(response) {
		return nil
	}
	price, err, admitted := sessionPrice(event)
	if !admitted || err != nil && !errors.Is(err, budget.ErrUnknownModel) {
		return err
	}
	runtime.usageMu.Lock()
	defer runtime.usageMu.Unlock()
	// Only the root's SDK summary needs suppressing; a child is not part
	// of that summary even when the parent has no budget hook of its own.
	if delegated, _ := ctx.Value(subagentActiveKey{}).(bool); !delegated {
		runtime.roundUsage = true
	}
	return runtime.addUsageLocked(response.Usage, price, err)
}

func (deliveryUsageHook) Before(ctx context.Context, event *hooks.Event) error {
	lease, ok := execution.OperationLeaseFromContext(ctx)
	if !ok || event.Type != hooks.EventModelCallBefore {
		return nil
	}
	request, ok := event.Input.(*model.ChatRequest)
	if !ok || event.Metadata == nil {
		return execution.ErrInvalidDelivery
	}
	provider, ok := event.Metadata["provider"].(model.Provider)
	if !ok || provider == nil {
		return execution.ErrInvalidDelivery
	}
	identity, ok := agent.RunIdentityFromContext(ctx)
	callSeq, _ := event.Metadata["correlation_id"].(string)
	if !ok || identity.InvocationID == "" || callSeq == "" {
		return execution.ErrInvalidDelivery
	}
	modelID := request.Model
	if modelID == "" {
		modelID = provider.Model()
	}
	input := reservationInputTokens(event, request, modelID)
	if input < 0 || request.MaxTokens > math.MaxInt-input {
		return execution.ErrInvalidDelivery
	}
	maximum := request.MaxTokens
	if maximum < 0 {
		return execution.ErrInvalidDelivery
	}
	if lease.Lease.Delivery.MaxCostMicrodollars > 0 && maximum == 0 {
		// A capped request must reserve a finite output allowance before the
		// provider sees it. Uncapped legacy requests retain their model default.
		maximum = cappedOutputTokens
		request.MaxTokens = maximum
	}
	if maximum > math.MaxInt-input {
		return execution.ErrInvalidDelivery
	}
	estimate := input + maximum
	price, priceErr, admitted := sessionPrice(event)
	if !admitted {
		price, priceErr = budget.PriceForModel(modelID)
	} else if priceErr != nil && !errors.Is(priceErr, budget.ErrUnknownModel) {
		return priceErr
	}
	known := priceErr == nil
	if lease.Lease.Delivery.MaxCostMicrodollars > 0 && priceErr != nil {
		return execution.ErrUnknownPricing
	}
	var reserved int64
	if known {
		cost, err := price.ReserveCost(input, maximum)
		if err != nil {
			return fmt.Errorf("price delivery model call: %w", err)
		}
		reserved = int64(cost)
	}
	callID := identity.InvocationID + ":" + callSeq
	record, err := lease.Store.ReserveUsageLease(ctx, lease.Lease, execution.UsageReservation{
		CallID: callID, NodeID: identity.NodeID, Provider: provider.Name(), Model: modelID,
		EstimateTokens: int64(estimate), ReservedMicrodollars: reserved, KnownPrice: known,
	})
	if err != nil {
		return fmt.Errorf("reserve delivery model usage: %w", err)
	}
	if record.Status != "reserved" {
		return execution.ErrUsageOutcomeUnknown
	}
	event.Metadata["delivery_usage_call_id"] = callID
	event.Metadata["delivery_usage_started"] = time.Now()
	event.Metadata["delivery_usage_price"] = price
	event.Metadata["delivery_usage_price_known"] = known
	return nil
}

func (deliveryUsageHook) After(ctx context.Context, event *hooks.Event) error {
	lease, ok := execution.OperationLeaseFromContext(ctx)
	if !ok || event.Type != hooks.EventModelCallAfter {
		return nil
	}
	// The provider may have billed even when its worker context was canceled.
	// Persist the usage under a bounded worker-owned cleanup context.
	accountingCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	callID, _ := event.Metadata["delivery_usage_call_id"].(string)
	started, _ := event.Metadata["delivery_usage_started"].(time.Time)
	if callID == "" || started.IsZero() {
		return execution.ErrInvalidDelivery
	}
	if attempts, ok := event.Metadata["provider_attempts"].(int); ok && attempts == 0 {
		return lease.Store.CancelUnusedReservation(accountingCtx, lease.Lease.Delivery.DeliveryScope, lease.Lease.Delivery.ID, callID)
	}
	response, _ := event.Output.(*model.ChatResponse)
	if !budget.ReportedUsage(response) {
		return lease.Store.MarkProviderUsageUnknownWithDuration(accountingCtx, lease.Lease.Delivery.DeliveryScope, lease.Lease.Delivery.ID, callID, time.Since(started).Nanoseconds())
	}
	actual := execution.IncurredUsage{
		InputTokens: int64(response.Usage.UncachedPromptTokens()), OutputTokens: int64(response.Usage.CompletionTokens),
		CacheReadTokens: int64(response.Usage.CacheReadTokens), CacheCreationTokens: int64(response.Usage.CacheCreationTokens),
		ProviderNanoseconds: time.Since(started).Nanoseconds(),
	}
	known, _ := event.Metadata["delivery_usage_price_known"].(bool)
	if known {
		price, _ := event.Metadata["delivery_usage_price"].(budget.ModelPrice)
		cost, err := price.IncurredCost(response.Usage)
		if err != nil {
			_, recordErr := lease.Store.ReconcileUsage(accountingCtx, lease.Lease.Delivery.DeliveryScope, lease.Lease.Delivery.ID, callID, actual)
			return errors.Join(fmt.Errorf("price incurred model usage: %w", err), execution.ErrUsageOutcomeUnknown, recordErr)
		}
		actual.CostKnown, actual.CostMicrodollars = true, int64(cost)
	}
	_, err := lease.Store.ReconcileUsage(accountingCtx, lease.Lease.Delivery.DeliveryScope, lease.Lease.Delivery.ID, callID, actual)
	return err
}
