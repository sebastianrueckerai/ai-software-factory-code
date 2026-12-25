package console

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// checkAnalysis is attach_analysis's check: what was found and the
// recommendation's grounds, on a card of the project. Which ask the
// analysis joins the store reads with the write: one already settled is
// done, and a card with no ask needs escalate, not an analysis.
func (t *turn) checkAnalysis(in *toolInput) error {
	if t.c.cfg.AttachAnalysis == nil {
		return refuse(http.StatusConflict, "this factory records no analysis in its asks")
	}
	return t.checkFound(in)
}

// checkHandUp is hand_up's check: checkAnalysis's on a factory that hands
// cases up or records analyses.
func (t *turn) checkHandUp(in *toolInput) error {
	if t.c.cfg.HandUpRung2 == nil && t.c.cfg.AttachAnalysis == nil {
		return refuse(http.StatusConflict, "this factory hands no case up")
	}
	return t.checkFound(in)
}

// checkFound is what attach_analysis and hand_up check alike: what was
// found, the recommendation's grounds, and a card of the project whose case
// this turn may act on.
func (t *turn) checkFound(in *toolInput) error {
	found, recommendation := strings.TrimSpace(in.Found), strings.TrimSpace(in.Recommendation)
	switch {
	case found == "" || len(found) > 2000:
		return refuse(http.StatusBadRequest, fmt.Sprintf("found: what you learned about the ask, 1 to 2000 characters; yours has %d", len(found)))
	case len(recommendation) > 2000:
		return refuse(http.StatusBadRequest, "`recommendation`: 0 to 2000 characters, empty to suggest none")
	}
	if faults := cases.GroundsFaults(recommendation); len(faults) > 0 {
		return refuse(http.StatusBadRequest, "recommendation: "+strings.Join(faults, " ")+" The answer you would pick goes in `recommended`, by its value or its label, and its reason here in plain words.")
	}
	k, err := t.card(*in)
	if err != nil {
		return err
	}
	id := in.CaseID
	if id == 0 {
		// a hand-up that names no case takes the card's case on its rungs
		open, err := t.c.cfg.OpenCasesOf(t.r.Context(), k.ID)
		if err != nil {
			log.Printf("console: the cases of %s: %v", k.ID, err)
			return refuse(http.StatusServiceUnavailable, "The card's cases could not be read, so nothing was handed up. Try again.")
		}
		if i := slices.IndexFunc(open, func(c cases.Case) bool { return c.Status == cases.CaseOpen }); i >= 0 {
			id = open[i].ID
		}
	}
	return t.heldCase(k, id)
}

// handUpCase is the hand_up tool: the case the turn's wake holds goes to
// the human with what the agent found and recommends, rung 2's step ending
// handed up. A case rung 2 holds no more takes the analysis beside its ask,
// as attach_analysis records it.
func (t *turn) handUpCase(in toolInput) (string, error) {
	k, err := t.card(in)
	if err != nil {
		return "", err
	}
	if t.c.cfg.HandUpRung2 != nil {
		rec := factoryd.RungTwoRecommendation{Grounds: strings.TrimSpace(in.Recommendation), Reason: strings.TrimSpace(in.Reason)}
		if in.Recommended != nil {
			rec.Action, rec.Args = cmp.Or(strings.TrimSpace(in.Recommended.Answer), strings.TrimSpace(in.Recommended.Action)), in.Recommended.Args
		}
		handled, err := t.c.cfg.HandUpRung2(t.r.Context(), k.ID, in.CaseID, strings.TrimSpace(in.Found), rec, t.readList())
		var refused factoryd.ErrActRefused
		switch {
		case errors.As(err, &refused):
			return "", refuse(http.StatusConflict, refused.Error()+".")
		case err != nil:
			log.Printf("console: the hand-up by %s on %s: %v", t.a.who(), t.p.Repository, err)
			return "", refuse(http.StatusBadGateway, fmt.Sprintf("The hand-up could not be recorded: %s. Hand the case up again.", errText(err)))
		case handled != 0:
			return fmt.Sprintf(handedUp+"%d to the human with your analysis and recommendation; the card waits at its face.", k.IssueNumber), nil
		case t.c.cfg.AttachAnalysis == nil:
			return "", refuse(http.StatusConflict, fmt.Sprintf("No case of #%d waits at rung 2, so nothing was handed up.", k.IssueNumber))
		}
	}
	return t.attachAnalysis(in)
}

// attachAnalysis is the attach_analysis tool: what the agent found about
// a card's ask, recorded on the card, where the human reads it beside the
// ask (the main agent concept); no inbox row repeats it, and no case moves.
func (t *turn) attachAnalysis(in toolInput) (string, error) {
	found, recommendation := strings.TrimSpace(in.Found), strings.TrimSpace(in.Recommendation)
	k, err := t.card(in)
	if err != nil {
		return "", err
	}
	err = t.c.cfg.AttachAnalysis(t.r.Context(), k.ID, found, recommendation,
		kernel.Event{Repository: t.p.Repository, Actor: t.a.approver(), Via: kernel.ViaChat})
	var settled *messenger.AskSettledError
	var unshown *messenger.AskUnshownError
	switch {
	case errors.As(err, &settled):
		line := fmt.Sprintf("The question of #%d is %s", k.IssueNumber, settled.Word)
		if settled.By != "" {
			line += " by " + settled.By
		}
		return "", refuse(http.StatusConflict, line+". A settled ask is done. `escalate` files a new one when you need a human.")
	case errors.As(err, &unshown):
		return "", refuse(http.StatusConflict, fmt.Sprintf("The question of #%d holds no open ask, so no card shows an analysis of it. "+
			"Tell the human in the chat, or `escalate` when a human must decide.", k.IssueNumber))
	case errors.Is(err, messenger.ErrNoAsk):
		return "", refuse(http.StatusNotFound, fmt.Sprintf("Card #%d asks nothing in the chat. `escalate` files an ask when you need a human.", k.IssueNumber))
	case err != nil:
		log.Printf("console: the analysis by %s on %s: %v", t.a.who(), t.p.Repository, err)
		return "", refuse(http.StatusBadGateway, fmt.Sprintf("The analysis could not be recorded: %s. Attach the analysis again.", errText(err)))
	}
	return fmt.Sprintf("Recorded the analysis on the card #%d; the humans read it beside its ask there.", k.IssueNumber), nil
}

// handedUp opens the tool's answer when the analysis handed the case to
// the human: the inbox reads that the turn asks the human on a card.
const handedUp = "Handed #"

// groundsRefusal refuses a recommendation that fails the one check every
// writer of grounds meets (factoryd.GroundsFaults), with its faults named.
func groundsRefusal(recommendation string) error {
	if faults := cases.GroundsFaults(recommendation); len(faults) > 0 {
		return refuse(http.StatusBadRequest, "recommendation: "+strings.Join(faults, " "))
	}
	return nil
}
