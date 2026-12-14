package rbac

import (
	"context"
	"fmt"

	"github.com/content-services/content-sources-backend/pkg/clients/kessel_client"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// KesselClientWrapper is a Kessel implementation of the ClientWrapper interface
type KesselClientWrapper struct {
	kesselClient kessel_client.KesselClient
}

// LightwellAccessResolver resolves what a caller may do in Lightwell.
type LightwellAccessResolver interface {
	ResolveLightwellAccess(ctx context.Context) (LightwellAccess, error)
}

// NewKesselClientWrapper creates a new Kessel RBAC client
func NewKesselClientWrapper() (*KesselClientWrapper, error) {
	kesselClient, err := kessel_client.NewKesselClient()
	if err != nil {
		return nil, fmt.Errorf("failed to create kessel client: %w", err)
	}

	return &KesselClientWrapper{kesselClient: kesselClient}, nil
}

// Allowed checks if the user has permission to perform the given verb on the given resource
func (k *KesselClientWrapper) Allowed(ctx context.Context, resource Resource, verb Verb) (bool, error) {
	logger := zerolog.Ctx(ctx)

	// Get identity from context
	id := identity.GetIdentity(ctx)
	if id.Identity.User == nil && id.Identity.ServiceAccount == nil {
		logger.Error().Msg("no user or service account identity found in context")
		return false, fmt.Errorf("no user or service account identity found in context")
	}

	workspaceID, _, err := k.kesselClient.GetDefaultWorkspaceID(ctx, id.Identity.OrgID)
	if err != nil {
		return false, fmt.Errorf("failed to get root workspace ID: %w", err)
	}
	log.Debug().Msgf("[Kessel] WorkspaceID: %s - OrgID: %s", workspaceID, id.Identity.OrgID)

	kesselPermission := mapToKesselPermission(resource, verb)

	if verb == RbacVerbRead {
		return k.kesselClient.CheckRead(ctx, workspaceID, kesselPermission)
	} else {
		return k.kesselClient.CheckWrite(ctx, workspaceID, kesselPermission)
	}
}

// ResolveLightwellAccess checks the legacy repositories read permission first, so existing
// users keep a single permission check. Only callers without it have the Lightwell
// permissions checked, in one bulk request.
func (k *KesselClientWrapper) ResolveLightwellAccess(ctx context.Context) (LightwellAccess, error) {
	id := identity.GetIdentity(ctx)
	if id.Identity.User == nil && id.Identity.ServiceAccount == nil {
		return LightwellAccess{}, fmt.Errorf("no user or service account identity found in context")
	}

	workspaceID, _, err := k.kesselClient.GetDefaultWorkspaceID(ctx, id.Identity.OrgID)
	if err != nil {
		return LightwellAccess{}, fmt.Errorf("failed to get root workspace ID: %w", err)
	}

	legacy, err := k.kesselClient.CheckRead(ctx, workspaceID, mapToKesselPermission(ResourceRepositories, RbacVerbRead))
	if err != nil {
		return LightwellAccess{}, fmt.Errorf("failed to check repositories read permission: %w", err)
	}
	if legacy {
		return NewLightwellAccess(true, nil), nil
	}

	relations := make([]string, 0, len(AllLightwellPermissions))
	for _, p := range AllLightwellPermissions {
		relations = append(relations, p.KesselRelation())
	}
	allowed, err := k.kesselClient.CheckBulk(ctx, workspaceID, relations)
	if err != nil {
		return LightwellAccess{}, fmt.Errorf("failed to check lightwell permissions: %w", err)
	}

	granted := make(map[LightwellPermission]bool, len(AllLightwellPermissions))
	for _, p := range AllLightwellPermissions {
		granted[p] = allowed[p.KesselRelation()]
	}
	return NewLightwellAccess(false, granted), nil
}

// mapToKesselPermission maps rbac v1 verbs to kessel verbs
func mapToKesselPermission(resource Resource, verb Verb) string {
	// Skip invalid resources
	if resource == ResourceAny || resource == ResourceUndefined || string(resource) == "" {
		return ""
	}

	// Map verb to action suffix
	var kesselVerb string
	switch verb {
	case RbacVerbRead:
		kesselVerb = "view"
	case RbacVerbWrite:
		kesselVerb = "edit"
	case RbacVerbUpload:
		kesselVerb = "upload"
	default:
		return ""
	}

	var kesselResource string
	switch resource {
	case ResourceRepositories:
		kesselResource = "repository"
	case ResourceTemplates:
		kesselResource = "template"
	}

	return fmt.Sprintf("content_sources_%s_%s", kesselResource, kesselVerb)
}
