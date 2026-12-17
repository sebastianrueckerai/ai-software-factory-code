package activityio

import (
	"cmp"
	"time"
)

// Anchor is a comment on the task's issue that later comments answer, by
// the comments' ids (AnswerOf): a face of an ask, which asked question, or
// an information request (request); withdrawn is the comment of the ask's
// withdrawal, 0 while none.
type Anchor struct {
	Comment   int64  `json:"-"`
	Question  string `json:"-"`
	Request   bool   `json:"-"`
	Withdrawn int64  `json:"-"`
}

// AnswerOf is the escalation of anchors that comment c answers, by the
// comments' ids alone, so a late webhook changes nothing: the newest
// anchor before c, unless that is an information request or was withdrawn
// before c; nil for none. Reconcile (answersFrom) and the live run
// (fileAnswer) read the human's answers by it.
func AnswerOf(anchors []Anchor, c int64) *Anchor {
	var a *Anchor
	for i := range anchors {
		if anchors[i].Comment < c && (a == nil || anchors[i].Comment > a.Comment) {
			a = &anchors[i]
		}
	}
	if a == nil || a.Request || a.Withdrawn != 0 && a.Withdrawn < c {
		return nil
	}
	return a
}

// AnswerKey names an answer by its escalation's comment and its own: the
// human's answers go newest escalation first, each escalation's in the
// order they were written.
type AnswerKey struct {
	Escalation, Comment, CaseID int64 `json:"-"`
}

func (k AnswerKey) Compare(o AnswerKey) int {
	return cmp.Or(cmp.Compare(o.Escalation, k.Escalation), cmp.Compare(k.Comment, o.Comment), cmp.Compare(k.CaseID, o.CaseID))
}

func Earliest(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
