package artifacts

import "fmt"

// Action is the sealed sum type of operations governed by artifacts policy.
//
//sumtype:decl
type Action interface {
	isAction()
}

// ActionRead reads an artifact.
type ActionRead struct{}

func (ActionRead) isAction() {}

// ActionPublish publishes a version requesting Target.
type ActionPublish struct{ Target Target }

func (ActionPublish) isAction() {}

// ActionPromote promotes a preview version to live.
type ActionPromote struct{}

func (ActionPromote) isAction() {}

// ActionSetVisibility changes an artifact's visibility.
type ActionSetVisibility struct{}

func (ActionSetVisibility) isAction() {}

// ActionShare creates a share link.
type ActionShare struct{}

func (ActionShare) isAction() {}

// ActionUnshare revokes a share link.
type ActionUnshare struct{}

func (ActionUnshare) isAction() {}

// ActionDomains manages custom domains.
type ActionDomains struct{}

func (ActionDomains) isAction() {}

// ActionDelete moves an artifact to Recently deleted.
type ActionDelete struct{}

func (ActionDelete) isAction() {}

// ActionRestore restores a deleted artifact.
type ActionRestore struct{}

func (ActionRestore) isAction() {}

// ActionComment adds a comment.
type ActionComment struct{}

func (ActionComment) isAction() {}

// ActionResolveComment resolves or unresolves a comment.
type ActionResolveComment struct{}

func (ActionResolveComment) isAction() {}

// Effective is the sealed sum type describing what an allowed Action does.
//
//sumtype:decl
type Effective interface {
	isEffective()
}

// EffectiveAllowed permits the action directly.
type EffectiveAllowed struct{}

func (EffectiveAllowed) isEffective() {}

// EffectivePublish permits a publish landing at Target (which may be forced to Preview).
type EffectivePublish struct{ Target Target }

func (EffectivePublish) isEffective() {}

// RefusalKind categorizes why an artifact action was refused.
type RefusalKind uint8

const (
	// RefusalAgentMayNot indicates an agent tried an owner-only action.
	RefusalAgentMayNot RefusalKind = iota + 1
	// RefusalDeleted indicates the artifact is in Recently deleted.
	RefusalDeleted
	// RefusalMissing indicates the artifact does not exist.
	RefusalMissing
)

// Refusal explains why May denied an Action.
type Refusal struct {
	Kind    RefusalKind
	Blocked string
}

func (r Refusal) Error() string {
	switch r.Kind {
	case RefusalAgentMayNot:
		return fmt.Sprintf("Agents can't %s; ask the owner to do it in the hub.", r.Blocked)
	case RefusalDeleted:
		return "That artifact is in Recently deleted; restore it first."
	case RefusalMissing:
		return "No artifact by that name."
	}
	return "action refused"
}

// May decides whether by may perform action on a (nil if it does not exist yet),
// given liveShares active share links.
func May(by Publisher, action Action, a *Artifact, liveShares int) (Effective, error) {
	deleted := a != nil && a.DeletedAt != nil
	switch action.(type) {
	case ActionRestore, ActionPublish:
	case ActionRead, ActionPromote, ActionSetVisibility, ActionShare, ActionUnshare,
		ActionDomains, ActionDelete, ActionComment, ActionResolveComment:
		if a == nil {
			return nil, Refusal{Kind: RefusalMissing}
		}
		if deleted {
			return nil, Refusal{Kind: RefusalDeleted}
		}
	}
	if _, isPub := action.(ActionPublish); isPub && deleted {
		return nil, Refusal{Kind: RefusalDeleted}
	}

	agent := by.IsAgent()
	seenByOthers := (a != nil && a.Visibility.Effective() == VisibilityPublic) || liveShares > 0

	switch act := action.(type) {
	case ActionRead, ActionComment:
		return EffectiveAllowed{}, nil
	case ActionPublish:
		if agent && seenByOthers {
			return EffectivePublish{Target: TargetPreview}, nil
		}
		return EffectivePublish{Target: act.Target.Effective()}, nil
	case ActionPromote:
		if agent && seenByOthers {
			return nil, Refusal{Kind: RefusalAgentMayNot, Blocked: "promote an artifact others can see"}
		}
		return EffectiveAllowed{}, nil
	case ActionSetVisibility:
		if !agent {
			return EffectiveAllowed{}, nil
		}
		return nil, Refusal{Kind: RefusalAgentMayNot, Blocked: "change who sees an artifact"}
	case ActionShare, ActionUnshare:
		if !agent {
			return EffectiveAllowed{}, nil
		}
		return nil, Refusal{Kind: RefusalAgentMayNot, Blocked: "manage share links"}
	case ActionDomains:
		if !agent {
			return EffectiveAllowed{}, nil
		}
		return nil, Refusal{Kind: RefusalAgentMayNot, Blocked: "manage domains"}
	case ActionDelete:
		if !agent {
			return EffectiveAllowed{}, nil
		}
		return nil, Refusal{Kind: RefusalAgentMayNot, Blocked: "delete or restore artifacts"}
	case ActionRestore:
		if !agent {
			if a == nil {
				return nil, Refusal{Kind: RefusalMissing}
			}
			return EffectiveAllowed{}, nil
		}
		return nil, Refusal{Kind: RefusalAgentMayNot, Blocked: "delete or restore artifacts"}
	case ActionResolveComment:
		if !agent {
			return EffectiveAllowed{}, nil
		}
		return nil, Refusal{Kind: RefusalAgentMayNot, Blocked: "resolve comments"}
	}
	return nil, Refusal{Kind: RefusalMissing}
}
