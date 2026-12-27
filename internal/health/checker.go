package health

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/adapter"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/notify"
)

// Policy is what an operator has asked for. Read fresh on every pass, so a
// change in the settings screen takes effect on the next one rather than at
// the next restart.
type Policy struct {
	// Ask models nobody has used. Off means uptime comes from readers only,
	// and a model with no readers stays unknown, except one this checker has
	// switched off: that one is still asked, because a probe is the only way
	// it can answer again.
	Probe bool
	// How far back counts as evidence, and therefore how quiet a model has to
	// be before it is asked directly.
	Window time.Duration
	// Turn a model off after this many failures in a row, and on again when
	// it answers. Zero means never.
	DisableAfter int
	// Turn a model off when its success rate over the window falls below this
	// percentage. Zero means never. Separate from DisableAfter because a
	// model can be badly broken without ever failing twice in a row — one
	// turn in four, all afternoon, is an outage nobody's counter catches.
	DisableBelow int
	// How long probe rows are kept.
	Retain time.Duration
	// When uptime was last reset by an administrator. Evidence before this
	// moment is excluded so a reset does not re-disable a model on old rows.
	ResetAt int64
}

// Checker runs one pass of the liveness policy.
//
// It is a plain method rather than a goroutine with a ticker of its own: the
// server already has a sweep on a timer, and a second one would be a second
// thing to reason about when something runs at the wrong moment.
type Checker struct {
	Store     *Store
	Models    *model.Store
	Providers ProviderResolver
	Registry  *adapter.Registry
	// How long one probe may take. A model that has not answered in this long
	// has failed as far as a reader is concerned.
	Timeout time.Duration
	// Set by the wiring; nil means "push nothing", which is what every
	// instance predating this feature and every test below gets.
	Notify *notify.Store
}

// Probeable reports whether a synthetic chat probe can say anything about a
// model. Audio models serve speech or transcription, not chat (the same rule
// the chat picker uses to hide them), and a pure image model has no chat
// endpoint. Sending either a chat "ping" fails for reasons that are not an
// outage and would trigger auto-disable; a mixed image model still serves chat
// and stays probeable.
func Probeable(record model.Model) bool {
	if record.SupportsTTS || record.SupportsASR {
		return false
	}
	return !record.SupportsImageGen || record.SupportsChatImageGen
}

// ProviderResolver is the one thing the checker needs from the provider store:
// a provider it can actually call, key and all. Named here rather than taking
// the store itself so this package does not depend on the whole of that one.
type ProviderResolver interface {
	Resolve(ctx context.Context, providerID string) (adapter.Provider, error)
}

// Run does one pass: probe what is quiet, then apply the enable and disable
// rules to everything.
//
// Errors are logged and not returned. A pass is a background sweep with
// nobody waiting on it, and one unreachable provider must not stop the models
// after it in the list from being checked.
func (c *Checker) Run(ctx context.Context, policy Policy) {
	if policy.Window <= 0 {
		policy.Window = 15 * time.Minute
	}
	if c.Timeout <= 0 {
		c.Timeout = 20 * time.Second
	}

	models, err := c.Models.ListAll(ctx, "")
	if err != nil {
		slog.ErrorContext(ctx, "health: list models", "error", err)
		return
	}
	since := time.Now().Add(-policy.Window).UnixMilli()
	if policy.ResetAt > since {
		since = policy.ResetAt
	}

	var rates map[string]Rate
	if policy.DisableBelow > 0 {
		rates, err = c.Store.Rates(ctx, since)
		if err != nil {
			slog.ErrorContext(ctx, "health: read success rates", "error", err)
			policy.DisableBelow = 0
		}
	}
	for _, record := range models {
		// Past the sweep's deadline every probe would fail at once with the
		// context error. The guard avoids provider calls that cannot succeed and
		// the misleading error logs they would produce; the writes that would
		// follow fail on the same expired context and are not recorded. The
		// models not reached are left for the next pass. This breaks rather than
		// returns so that retention below still runs.
		if ctx.Err() != nil {
			break
		}

		// A model an administrator switched off is not a model that is down.
		// The exception is one this checker switched off, which has to keep
		// being asked or it could never come back.
		if !record.Enabled && !record.AutoDisabled {
			continue
		}
		// Audio-only and image-only models do not serve chat completions;
		// sending a synthetic chat "ping" would falsely mark them down and
		// trigger auto-disable.
		if !Probeable(record) {
			continue
		}

		samples, err := c.Store.Samples(ctx, record.ID, since, max(sweepSampleLimit, policy.DisableAfter))
		if err != nil {
			slog.ErrorContext(ctx, "health: read samples", "model", record.ID, "error", err)
			continue
		}

		// Readers first. A model with traffic has better evidence than
		// anything a probe could add, and asking it again costs tokens to
		// learn nothing.
		// A failed synthetic probe is retried by a later sweep even when
		// the observation window still contains it. This lets consecutive
		// failures accumulate without spending probes on healthy traffic.
		rate := rates[record.ID]
		needsProbe := len(samples) == 0 || samples[0].Source == "system" && !samples[0].OK && time.Since(time.UnixMilli(samples[0].At)) >= 10*time.Minute
		if needsProbe && (policy.Probe || record.AutoDisabled) {
			if sample, ok := c.probe(ctx, record); ok {
				samples = append([]Sample{sample}, samples...)
				rate.Total++
				if sample.OK {
					rate.OK++
				}
			}
		}
		if len(samples) == 0 {
			continue
		}

		status := Summarise(record.ID, samples)
		if policy.DisableBelow > 0 {
			status.Samples, status.Uptime = rate.Total, rate.Share()
		}
		c.apply(ctx, record, status, policy)
	}

	if policy.Retain > 0 {
		// Not tied to the sweep's deadline: a pass that overran is the one most
		// in need of dropping the rows that have aged out. The minute bounds the
		// detached write so it cannot hold the sweep open.
		pruneCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if _, err := c.Store.Prune(pruneCtx, time.Now().Add(-policy.Retain).UnixMilli()); err != nil {
			slog.ErrorContext(ctx, "health: prune probes", "error", err)
		}
	}
}

// sweepSampleLimit bounds the samples one sweep reads for a model. A verdict
// is computed over what is read, so the bound also limits how far back a
// single sweep looks.
const sweepSampleLimit = 200

// disabledNoticeTimeout bounds the push that tells administrators a model was
// switched off. It is detached from the sweep's context, and it must not hold
// the sweep open for the models still to be checked.
const disabledNoticeTimeout = 5 * time.Second

func (c *Checker) probe(ctx context.Context, record model.Model) (Sample, bool) {
	target := record
	var err error
	if record.RouteToID != "" {
		target, err = c.Models.ByID(ctx, record.RouteToID)
		if err == nil && !target.Enabled {
			err = model.ErrDisabled
		}
		if err == nil {
			var enabled bool
			err = c.Store.db.QueryRow(ctx, `SELECT enabled FROM providers WHERE id = ?`, target.ProviderID).Scan(&enabled)
			if err == nil && !enabled {
				err = model.ErrDisabled
			}
		}
	}
	var upstream adapter.Provider
	if err == nil {
		upstream, err = c.Providers.Resolve(ctx, target.ProviderID)
	}
	if err != nil {
		// The provider is unreadable — a changed secret key, or it has been
		// deleted out from under the model. That is a failure of this model
		// from where a reader stands, so it is recorded as one.
		// A failed write is logged, as the probe's own write is below: the sample
		// returned here is the evidence this round acts on, so the store and the
		// log should not silently disagree with it.
		if writeErr := c.Store.Record(ctx, record.ID, false, "provider_unavailable", Message(err), 0); writeErr != nil {
			slog.ErrorContext(ctx, "health: record probe", "model", record.ID, "error", writeErr)
		}
		return Sample{At: time.Now().UnixMilli(), Code: "provider_unavailable",
			Message: Message(err), Source: "system"}, true
	}

	probeCtx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()

	if target.ReasoningStyle != "" {
		upstream.ReasoningStyle = target.ReasoningStyle
	}
	latency, err := Probe(probeCtx, c.Registry, upstream, target.Spec())
	code, message := "", ""
	if err != nil {
		code, message = Code(err), Message(err)
	}
	if writeErr := c.Store.Record(ctx, record.ID, err == nil, code, message, latency); writeErr != nil {
		slog.ErrorContext(ctx, "health: record probe", "model", record.ID, "error", writeErr)
	}
	return Sample{
		At: time.Now().UnixMilli(), OK: err == nil,
		Code: code, Message: message, Source: "system",
	}, true
}

// apply is the only place a model's enabled flag moves on its own.
func (c *Checker) apply(ctx context.Context, record model.Model, status Status, policy Policy) {
	// Back from the dead. Only a model this checker turned off: an operator
	// who disabled one has said something, and a model answering again is not
	// an argument against it.
	if record.AutoDisabled && status.State == StateUp {
		// Conditional for the same reason as the disable below: the snapshot
		// is from before the probes, so an operator may have changed the model
		// since. Only a row still carrying the checker's claim is switched on.
		flipped, err := c.Models.EnableIfAutoDisabled(ctx, record.ID)
		if err != nil {
			slog.ErrorContext(ctx, "health: re-enable", "model", record.ID, "error", err)
			return
		}
		if flipped {
			slog.InfoContext(ctx, "model answering again, enabled",
				"model", record.ID, "name", record.DisplayName)
		}
		return
	}

	if !record.Enabled {
		return
	}

	reason, why := "", ""
	switch {
	case policy.DisableAfter > 0 && status.FailuresInARow >= policy.DisableAfter:
		reason = "failures in a row"
		why = fmt.Sprintf("%d in a row", status.FailuresInARow)
	case policy.DisableBelow > 0 &&
		status.Samples >= MinSamplesToJudge &&
		status.Uptime*100 < float64(policy.DisableBelow):
		reason = "success rate"
		why = fmt.Sprintf("%.0f%% of %d", status.Uptime*100, status.Samples)
	default:
		return
	}

	// Conditional on the row still being enabled, not an unconditional write
	// of the snapshot's decision: two instances sharing a database can both
	// read this same model as enabled and both decide to disable it here, and
	// only one of those two writes should actually flip it — the other must
	// see there is nothing left to do, or it pushes the notice below a
	// second time for a disable nobody but the first instance actually did.
	flipped, err := c.Models.DisableIfEnabled(ctx, record.ID)
	if err != nil {
		slog.ErrorContext(ctx, "health: disable", "model", record.ID, "error", err)
		return
	}
	if !flipped {
		return
	}
	slog.WarnContext(ctx, "model disabled",
		"model", record.ID, "name", record.DisplayName,
		"reason", reason, "detail", why, "code", status.LastCode)

	// Detached with its own short timeout: this runs inside a sweep on a
	// shared context, and a slow notify write must not shorten the pass for
	// the models still left to check after this one.
	if c.Notify != nil {
		pushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), disabledNoticeTimeout)
		defer cancel()
		if err := c.Notify.Push(pushCtx, nil, notify.Notification{
			Audience: notify.AudienceAdmins, Permission: "availability",
			Kind: "model_disabled", Params: map[string]any{"model": record.DisplayName},
			Link: "/admin/availability",
		}); err != nil {
			slog.ErrorContext(ctx, "health: notify model disabled", "error", err, "model", record.ID)
		}
	}
}
