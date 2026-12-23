// Package uiapi implements the coordinator-side CSIL-RPC dispatcher for the
// ReactorcideAuth and ReactorcideUi services (coordinator_api/csil/reactorcide-ui.csil).
//
// StubAuth and StubUi are placeholder implementations of the generated
// csilapi.ReactorcideAuth / csilapi.ReactorcideUi interfaces: every op
// returns ServiceError{code:"unimplemented"}. They let the coordinator mount
// POST /csil/v1/rpc and build or serve before the real implementations are
// available.
package uiapi

import (
	"context"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/uiapi/csilapi"
)

// StubAuth is a ReactorcideAuth implementation where every op returns
// ServiceError{code:"unimplemented"}.
type StubAuth struct{}

// NewStubAuth returns a StubAuth.
func NewStubAuth() *StubAuth { return &StubAuth{} }

var _ csilapi.ReactorcideAuth = (*StubAuth)(nil)

func (StubAuth) GetAuthConfig(ctx context.Context, req csilapi.GetAuthConfigRequest) (csilapi.GetAuthConfigResponse, error) {
	return csilapi.GetAuthConfigResponse{}, ErrUnimplemented("ReactorcideAuth/get-auth-config")
}

func (StubAuth) BeginLogin(ctx context.Context, req csilapi.BeginLoginRequest) (csilapi.BeginLoginResponse, error) {
	return csilapi.BeginLoginResponse{}, ErrUnimplemented("ReactorcideAuth/begin-login")
}

func (StubAuth) CompleteLogin(ctx context.Context, req csilapi.CompleteLoginRequest) (csilapi.CompleteLoginResponse, error) {
	return csilapi.CompleteLoginResponse{}, ErrUnimplemented("ReactorcideAuth/complete-login")
}

func (StubAuth) Authenticate(ctx context.Context, req csilapi.AuthenticateRequest) (csilapi.AuthenticateResponse, error) {
	return csilapi.AuthenticateResponse{}, ErrUnimplemented("ReactorcideAuth/authenticate")
}

func (StubAuth) Logout(ctx context.Context, req csilapi.LogoutRequest) (csilapi.LogoutResponse, error) {
	return csilapi.LogoutResponse{}, ErrUnimplemented("ReactorcideAuth/logout")
}

func (StubAuth) BootstrapAdmin(ctx context.Context, req csilapi.BootstrapAdminRequest) (csilapi.BootstrapAdminResponse, error) {
	return csilapi.BootstrapAdminResponse{}, ErrUnimplemented("ReactorcideAuth/bootstrap-admin")
}

// StubUi is a ReactorcideUi implementation where every op returns
// ServiceError{code:"unimplemented"}.
type StubUi struct{}

// NewStubUi returns a StubUi.
func NewStubUi() *StubUi { return &StubUi{} }

var _ csilapi.ReactorcideUi = (*StubUi)(nil)

func (StubUi) GetCapabilities(ctx context.Context, req csilapi.GetCapabilitiesRequest) (csilapi.GetCapabilitiesResponse, error) {
	return csilapi.GetCapabilitiesResponse{}, ErrUnimplemented("ReactorcideUi/get-capabilities")
}

func (StubUi) ListOrgs(ctx context.Context, req csilapi.ListOrgsRequest) (csilapi.ListOrgsResponse, error) {
	return csilapi.ListOrgsResponse{}, ErrUnimplemented("ReactorcideUi/list-orgs")
}

func (StubUi) CreateOrg(ctx context.Context, req csilapi.CreateOrgRequest) (csilapi.CreateOrgResponse, error) {
	return csilapi.CreateOrgResponse{}, ErrUnimplemented("ReactorcideUi/create-org")
}

func (StubUi) UpdateOrg(ctx context.Context, req csilapi.UpdateOrgRequest) (csilapi.UpdateOrgResponse, error) {
	return csilapi.UpdateOrgResponse{}, ErrUnimplemented("ReactorcideUi/update-org")
}

func (StubUi) SetDefaultOrg(ctx context.Context, req csilapi.SetDefaultOrgRequest) (csilapi.SetDefaultOrgResponse, error) {
	return csilapi.SetDefaultOrgResponse{}, ErrUnimplemented("ReactorcideUi/set-default-org")
}

func (StubUi) DeleteOrg(ctx context.Context, req csilapi.DeleteOrgRequest) (csilapi.DeleteOrgResponse, error) {
	return csilapi.DeleteOrgResponse{}, ErrUnimplemented("ReactorcideUi/delete-org")
}

func (StubUi) ListExecutionProfiles(ctx context.Context, req csilapi.ListExecutionProfilesRequest) (csilapi.ListExecutionProfilesResponse, error) {
	return csilapi.ListExecutionProfilesResponse{}, ErrUnimplemented("ReactorcideUi/list-execution-profiles")
}
func (StubUi) PutExecutionProfile(ctx context.Context, req csilapi.PutExecutionProfileRequest) (csilapi.PutExecutionProfileResponse, error) {
	return csilapi.PutExecutionProfileResponse{}, ErrUnimplemented("ReactorcideUi/put-execution-profile")
}
func (StubUi) DeleteExecutionProfile(ctx context.Context, req csilapi.DeleteExecutionProfileRequest) (csilapi.DeleteExecutionProfileResponse, error) {
	return csilapi.DeleteExecutionProfileResponse{}, ErrUnimplemented("ReactorcideUi/delete-execution-profile")
}
func (StubUi) ListWorkerClasses(ctx context.Context, req csilapi.ListWorkerClassesRequest) (csilapi.ListWorkerClassesResponse, error) {
	return csilapi.ListWorkerClassesResponse{}, ErrUnimplemented("ReactorcideUi/list-worker-classes")
}
func (StubUi) PutWorkerClass(ctx context.Context, req csilapi.PutWorkerClassRequest) (csilapi.PutWorkerClassResponse, error) {
	return csilapi.PutWorkerClassResponse{}, ErrUnimplemented("ReactorcideUi/put-worker-class")
}
func (StubUi) DeleteWorkerClass(ctx context.Context, req csilapi.DeleteWorkerClassRequest) (csilapi.DeleteWorkerClassResponse, error) {
	return csilapi.DeleteWorkerClassResponse{}, ErrUnimplemented("ReactorcideUi/delete-worker-class")
}
func (StubUi) SetWorkerClassPool(ctx context.Context, req csilapi.SetWorkerClassPoolRequest) (csilapi.SetWorkerClassPoolResponse, error) {
	return csilapi.SetWorkerClassPoolResponse{}, ErrUnimplemented("ReactorcideUi/set-worker-class-pool")
}
func (StubUi) PrCommand(ctx context.Context, req csilapi.PrCommandRequest) (csilapi.PrCommandResponse, error) {
	return csilapi.PrCommandResponse{}, ErrUnimplemented("ReactorcideUi/pr-command")
}

func (StubUi) GetPrCommand(ctx context.Context, req csilapi.GetPrCommandRequest) (csilapi.GetPrCommandResponse, error) {
	return csilapi.GetPrCommandResponse{}, ErrUnimplemented("ReactorcideUi/get-pr-command")
}

func (StubUi) GetPrApprovals(ctx context.Context, req csilapi.GetPrApprovalsRequest) (csilapi.GetPrApprovalsResponse, error) {
	return csilapi.GetPrApprovalsResponse{}, ErrUnimplemented("ReactorcideUi/get-pr-approvals")
}

func (StubUi) GetCiTrustSettings(ctx context.Context, req csilapi.GetCiTrustSettingsRequest) (csilapi.GetCiTrustSettingsResponse, error) {
	return csilapi.GetCiTrustSettingsResponse{}, ErrUnimplemented("ReactorcideUi/get-ci-trust-settings")
}

func (StubUi) PutCiTrustSettings(ctx context.Context, req csilapi.PutCiTrustSettingsRequest) (csilapi.PutCiTrustSettingsResponse, error) {
	return csilapi.PutCiTrustSettingsResponse{}, ErrUnimplemented("ReactorcideUi/put-ci-trust-settings")
}

func (StubUi) ListProjects(ctx context.Context, req csilapi.ListProjectsRequest) (csilapi.ListProjectsResponse, error) {
	return csilapi.ListProjectsResponse{}, ErrUnimplemented("ReactorcideUi/list-projects")
}

func (StubUi) GetProject(ctx context.Context, req csilapi.GetProjectRequest) (csilapi.GetProjectResponse, error) {
	return csilapi.GetProjectResponse{}, ErrUnimplemented("ReactorcideUi/get-project")
}

func (StubUi) CreateProject(ctx context.Context, req csilapi.CreateProjectRequest) (csilapi.CreateProjectResponse, error) {
	return csilapi.CreateProjectResponse{}, ErrUnimplemented("ReactorcideUi/create-project")
}

func (StubUi) UpdateProject(ctx context.Context, req csilapi.UpdateProjectRequest) (csilapi.UpdateProjectResponse, error) {
	return csilapi.UpdateProjectResponse{}, ErrUnimplemented("ReactorcideUi/update-project")
}

func (StubUi) GetCiPolicy(ctx context.Context, req csilapi.GetCiPolicyRequest) (csilapi.GetCiPolicyResponse, error) {
	return csilapi.GetCiPolicyResponse{}, ErrUnimplemented("ReactorcideUi/get-ci-policy")
}

func (StubUi) PutCiPolicy(ctx context.Context, req csilapi.PutCiPolicyRequest) (csilapi.PutCiPolicyResponse, error) {
	return csilapi.PutCiPolicyResponse{}, ErrUnimplemented("ReactorcideUi/put-ci-policy")
}

func (StubUi) DeleteCiPolicy(ctx context.Context, req csilapi.DeleteCiPolicyRequest) (csilapi.DeleteCiPolicyResponse, error) {
	return csilapi.DeleteCiPolicyResponse{}, ErrUnimplemented("ReactorcideUi/delete-ci-policy")
}

func (StubUi) DeleteProject(ctx context.Context, req csilapi.DeleteProjectRequest) (csilapi.DeleteProjectResponse, error) {
	return csilapi.DeleteProjectResponse{}, ErrUnimplemented("ReactorcideUi/delete-project")
}

func (StubUi) ListGroups(ctx context.Context, req csilapi.ListGroupsRequest) (csilapi.ListGroupsResponse, error) {
	return csilapi.ListGroupsResponse{}, ErrUnimplemented("ReactorcideUi/list-groups")
}

func (StubUi) CreateGroup(ctx context.Context, req csilapi.CreateGroupRequest) (csilapi.CreateGroupResponse, error) {
	return csilapi.CreateGroupResponse{}, ErrUnimplemented("ReactorcideUi/create-group")
}

func (StubUi) UpdateGroup(ctx context.Context, req csilapi.UpdateGroupRequest) (csilapi.UpdateGroupResponse, error) {
	return csilapi.UpdateGroupResponse{}, ErrUnimplemented("ReactorcideUi/update-group")
}

func (StubUi) DeleteGroup(ctx context.Context, req csilapi.DeleteGroupRequest) (csilapi.DeleteGroupResponse, error) {
	return csilapi.DeleteGroupResponse{}, ErrUnimplemented("ReactorcideUi/delete-group")
}

func (StubUi) AddGroupMember(ctx context.Context, req csilapi.AddGroupMemberRequest) (csilapi.AddGroupMemberResponse, error) {
	return csilapi.AddGroupMemberResponse{}, ErrUnimplemented("ReactorcideUi/add-group-member")
}

func (StubUi) RemoveGroupMember(ctx context.Context, req csilapi.RemoveGroupMemberRequest) (csilapi.RemoveGroupMemberResponse, error) {
	return csilapi.RemoveGroupMemberResponse{}, ErrUnimplemented("ReactorcideUi/remove-group-member")
}

func (StubUi) ListGroupMembers(ctx context.Context, req csilapi.ListGroupMembersRequest) (csilapi.ListGroupMembersResponse, error) {
	return csilapi.ListGroupMembersResponse{}, ErrUnimplemented("ReactorcideUi/list-group-members")
}

func (StubUi) ListUsers(ctx context.Context, req csilapi.ListUsersRequest) (csilapi.ListUsersResponse, error) {
	return csilapi.ListUsersResponse{}, ErrUnimplemented("ReactorcideUi/list-users")
}

func (StubUi) ListRoleAssignments(ctx context.Context, req csilapi.ListRoleAssignmentsRequest) (csilapi.ListRoleAssignmentsResponse, error) {
	return csilapi.ListRoleAssignmentsResponse{}, ErrUnimplemented("ReactorcideUi/list-role-assignments")
}

func (StubUi) AssignRole(ctx context.Context, req csilapi.AssignRoleRequest) (csilapi.AssignRoleResponse, error) {
	return csilapi.AssignRoleResponse{}, ErrUnimplemented("ReactorcideUi/assign-role")
}

func (StubUi) RevokeRole(ctx context.Context, req csilapi.RevokeRoleRequest) (csilapi.RevokeRoleResponse, error) {
	return csilapi.RevokeRoleResponse{}, ErrUnimplemented("ReactorcideUi/revoke-role")
}

func (StubUi) ListWebhookSecrets(ctx context.Context, req csilapi.ListWebhookSecretsRequest) (csilapi.ListWebhookSecretsResponse, error) {
	return csilapi.ListWebhookSecretsResponse{}, ErrUnimplemented("ReactorcideUi/list-webhook-secrets")
}

func (StubUi) AddWebhookSecret(ctx context.Context, req csilapi.AddWebhookSecretRequest) (csilapi.AddWebhookSecretResponse, error) {
	return csilapi.AddWebhookSecretResponse{}, ErrUnimplemented("ReactorcideUi/add-webhook-secret")
}

func (StubUi) DeactivateWebhookSecret(ctx context.Context, req csilapi.DeactivateWebhookSecretRequest) (csilapi.DeactivateWebhookSecretResponse, error) {
	return csilapi.DeactivateWebhookSecretResponse{}, ErrUnimplemented("ReactorcideUi/deactivate-webhook-secret")
}

func (StubUi) DeleteWebhookSecret(ctx context.Context, req csilapi.DeleteWebhookSecretRequest) (csilapi.DeleteWebhookSecretResponse, error) {
	return csilapi.DeleteWebhookSecretResponse{}, ErrUnimplemented("ReactorcideUi/delete-webhook-secret")
}

func (StubUi) ListVcsCredentials(ctx context.Context, req csilapi.ListVcsCredentialsRequest) (csilapi.ListVcsCredentialsResponse, error) {
	return csilapi.ListVcsCredentialsResponse{}, ErrUnimplemented("ReactorcideUi/list-vcs-credentials")
}

func (StubUi) AddVcsCredential(ctx context.Context, req csilapi.AddVcsCredentialRequest) (csilapi.AddVcsCredentialResponse, error) {
	return csilapi.AddVcsCredentialResponse{}, ErrUnimplemented("ReactorcideUi/add-vcs-credential")
}

func (StubUi) DeactivateVcsCredential(ctx context.Context, req csilapi.DeactivateVcsCredentialRequest) (csilapi.DeactivateVcsCredentialResponse, error) {
	return csilapi.DeactivateVcsCredentialResponse{}, ErrUnimplemented("ReactorcideUi/deactivate-vcs-credential")
}

func (StubUi) DeleteVcsCredential(ctx context.Context, req csilapi.DeleteVcsCredentialRequest) (csilapi.DeleteVcsCredentialResponse, error) {
	return csilapi.DeleteVcsCredentialResponse{}, ErrUnimplemented("ReactorcideUi/delete-vcs-credential")
}

func (StubUi) SetSecret(ctx context.Context, req csilapi.SetSecretRequest) (csilapi.SetSecretResponse, error) {
	return csilapi.SetSecretResponse{}, ErrUnimplemented("ReactorcideUi/set-secret")
}

func (StubUi) DeleteSecret(ctx context.Context, req csilapi.DeleteSecretRequest) (csilapi.DeleteSecretResponse, error) {
	return csilapi.DeleteSecretResponse{}, ErrUnimplemented("ReactorcideUi/delete-secret")
}

func (StubUi) ListSecretPaths(ctx context.Context, req csilapi.ListSecretPathsRequest) (csilapi.ListSecretPathsResponse, error) {
	return csilapi.ListSecretPathsResponse{}, ErrUnimplemented("ReactorcideUi/list-secret-paths")
}

func (StubUi) ListSecretGrants(ctx context.Context, req csilapi.ListSecretGrantsRequest) (csilapi.ListSecretGrantsResponse, error) {
	return csilapi.ListSecretGrantsResponse{}, ErrUnimplemented("ReactorcideUi/list-secret-grants")
}

func (StubUi) CreateSecretGrant(ctx context.Context, req csilapi.CreateSecretGrantRequest) (csilapi.CreateSecretGrantResponse, error) {
	return csilapi.CreateSecretGrantResponse{}, ErrUnimplemented("ReactorcideUi/create-secret-grant")
}

func (StubUi) UpdateSecretGrant(ctx context.Context, req csilapi.UpdateSecretGrantRequest) (csilapi.UpdateSecretGrantResponse, error) {
	return csilapi.UpdateSecretGrantResponse{}, ErrUnimplemented("ReactorcideUi/update-secret-grant")
}

func (StubUi) DeleteSecretGrant(ctx context.Context, req csilapi.DeleteSecretGrantRequest) (csilapi.DeleteSecretGrantResponse, error) {
	return csilapi.DeleteSecretGrantResponse{}, ErrUnimplemented("ReactorcideUi/delete-secret-grant")
}

func (StubUi) CancelJob(ctx context.Context, req csilapi.CancelJobRequest) (csilapi.CancelJobResponse, error) {
	return csilapi.CancelJobResponse{}, ErrUnimplemented("ReactorcideUi/cancel-job")
}

func (StubUi) KillJob(ctx context.Context, req csilapi.KillJobRequest) (csilapi.KillJobResponse, error) {
	return csilapi.KillJobResponse{}, ErrUnimplemented("ReactorcideUi/kill-job")
}

func (StubUi) CancelWorkflow(ctx context.Context, req csilapi.CancelWorkflowRequest) (csilapi.CancelWorkflowResponse, error) {
	return csilapi.CancelWorkflowResponse{}, ErrUnimplemented("ReactorcideUi/cancel-workflow")
}

func (StubUi) RetryJob(ctx context.Context, req csilapi.RetryJobRequest) (csilapi.RetryJobResponse, error) {
	return csilapi.RetryJobResponse{}, ErrUnimplemented("ReactorcideUi/retry-job")
}

func (StubUi) RetryWorkflow(ctx context.Context, req csilapi.RetryWorkflowRequest) (csilapi.RetryWorkflowResponse, error) {
	return csilapi.RetryWorkflowResponse{}, ErrUnimplemented("ReactorcideUi/retry-workflow")
}

func (StubUi) RetryUnsuccessfulJobs(ctx context.Context, req csilapi.RetryUnsuccessfulJobsRequest) (csilapi.RetryUnsuccessfulJobsResponse, error) {
	return csilapi.RetryUnsuccessfulJobsResponse{}, ErrUnimplemented("ReactorcideUi/retry-unsuccessful-jobs")
}

func (StubUi) GetGlobalSettings(ctx context.Context, req csilapi.GetGlobalSettingsRequest) (csilapi.GetGlobalSettingsResponse, error) {
	return csilapi.GetGlobalSettingsResponse{}, ErrUnimplemented("ReactorcideUi/get-global-settings")
}

func (StubUi) UpdateGlobalSettings(ctx context.Context, req csilapi.UpdateGlobalSettingsRequest) (csilapi.UpdateGlobalSettingsResponse, error) {
	return csilapi.UpdateGlobalSettingsResponse{}, ErrUnimplemented("ReactorcideUi/update-global-settings")
}

func (StubUi) ListTrustedIdentities(ctx context.Context, req csilapi.ListTrustedIdentitiesRequest) (csilapi.ListTrustedIdentitiesResponse, error) {
	return csilapi.ListTrustedIdentitiesResponse{}, ErrUnimplemented("ReactorcideUi/list-trusted-identities")
}

func (StubUi) AddTrustedIdentity(ctx context.Context, req csilapi.AddTrustedIdentityRequest) (csilapi.AddTrustedIdentityResponse, error) {
	return csilapi.AddTrustedIdentityResponse{}, ErrUnimplemented("ReactorcideUi/add-trusted-identity")
}

func (StubUi) RemoveTrustedIdentity(ctx context.Context, req csilapi.RemoveTrustedIdentityRequest) (csilapi.RemoveTrustedIdentityResponse, error) {
	return csilapi.RemoveTrustedIdentityResponse{}, ErrUnimplemented("ReactorcideUi/remove-trusted-identity")
}

func (StubUi) ListTrustedDomainPatterns(ctx context.Context, req csilapi.ListTrustedDomainPatternsRequest) (csilapi.ListTrustedDomainPatternsResponse, error) {
	return csilapi.ListTrustedDomainPatternsResponse{}, ErrUnimplemented("ReactorcideUi/list-trusted-domain-patterns")
}

func (StubUi) AddTrustedDomainPattern(ctx context.Context, req csilapi.AddTrustedDomainPatternRequest) (csilapi.AddTrustedDomainPatternResponse, error) {
	return csilapi.AddTrustedDomainPatternResponse{}, ErrUnimplemented("ReactorcideUi/add-trusted-domain-pattern")
}

func (StubUi) RemoveTrustedDomainPattern(ctx context.Context, req csilapi.RemoveTrustedDomainPatternRequest) (csilapi.RemoveTrustedDomainPatternResponse, error) {
	return csilapi.RemoveTrustedDomainPatternResponse{}, ErrUnimplemented("ReactorcideUi/remove-trusted-domain-pattern")
}

func (StubUi) ListQueues(ctx context.Context, req csilapi.ListQueuesRequest) (csilapi.ListQueuesResponse, error) {
	return csilapi.ListQueuesResponse{}, ErrUnimplemented("ReactorcideUi/list-queues")
}

func (StubUi) CreateQueue(ctx context.Context, req csilapi.CreateQueueRequest) (csilapi.CreateQueueResponse, error) {
	return csilapi.CreateQueueResponse{}, ErrUnimplemented("ReactorcideUi/create-queue")
}

func (StubUi) RenameQueue(ctx context.Context, req csilapi.RenameQueueRequest) (csilapi.RenameQueueResponse, error) {
	return csilapi.RenameQueueResponse{}, ErrUnimplemented("ReactorcideUi/rename-queue")
}

func (StubUi) DeleteQueue(ctx context.Context, req csilapi.DeleteQueueRequest) (csilapi.DeleteQueueResponse, error) {
	return csilapi.DeleteQueueResponse{}, ErrUnimplemented("ReactorcideUi/delete-queue")
}

func (StubUi) ListWorkers(ctx context.Context, req csilapi.ListWorkersRequest) (csilapi.ListWorkersResponse, error) {
	return csilapi.ListWorkersResponse{}, ErrUnimplemented("ReactorcideUi/list-workers")
}

func (StubUi) SetWorkerStatus(ctx context.Context, req csilapi.SetWorkerStatusRequest) (csilapi.SetWorkerStatusResponse, error) {
	return csilapi.SetWorkerStatusResponse{}, ErrUnimplemented("ReactorcideUi/set-worker-status")
}

func (StubUi) DrainWorker(ctx context.Context, req csilapi.DrainWorkerRequest) (csilapi.DrainWorkerResponse, error) {
	return csilapi.DrainWorkerResponse{}, ErrUnimplemented("ReactorcideUi/drain-worker")
}

func (StubUi) ListPools(ctx context.Context, req csilapi.ListPoolsRequest) (csilapi.ListPoolsResponse, error) {
	return csilapi.ListPoolsResponse{}, ErrUnimplemented("ReactorcideUi/list-pools")
}

func (StubUi) CreatePool(ctx context.Context, req csilapi.CreatePoolRequest) (csilapi.CreatePoolResponse, error) {
	return csilapi.CreatePoolResponse{}, ErrUnimplemented("ReactorcideUi/create-pool")
}

func (StubUi) UpdatePool(ctx context.Context, req csilapi.UpdatePoolRequest) (csilapi.UpdatePoolResponse, error) {
	return csilapi.UpdatePoolResponse{}, ErrUnimplemented("ReactorcideUi/update-pool")
}

func (StubUi) DeletePool(ctx context.Context, req csilapi.DeletePoolRequest) (csilapi.DeletePoolResponse, error) {
	return csilapi.DeletePoolResponse{}, ErrUnimplemented("ReactorcideUi/delete-pool")
}

func (StubUi) CreateEnrollmentToken(ctx context.Context, req csilapi.CreateEnrollmentTokenRequest) (csilapi.CreateEnrollmentTokenResponse, error) {
	return csilapi.CreateEnrollmentTokenResponse{}, ErrUnimplemented("ReactorcideUi/create-enrollment-token")
}

func (StubUi) ListEnrollmentTokens(ctx context.Context, req csilapi.ListEnrollmentTokensRequest) (csilapi.ListEnrollmentTokensResponse, error) {
	return csilapi.ListEnrollmentTokensResponse{}, ErrUnimplemented("ReactorcideUi/list-enrollment-tokens")
}

func (StubUi) DeactivateEnrollmentToken(ctx context.Context, req csilapi.DeactivateEnrollmentTokenRequest) (csilapi.DeactivateEnrollmentTokenResponse, error) {
	return csilapi.DeactivateEnrollmentTokenResponse{}, ErrUnimplemented("ReactorcideUi/deactivate-enrollment-token")
}

func (StubUi) GetJobMetrics(ctx context.Context, req csilapi.GetJobMetricsRequest) (csilapi.GetJobMetricsResponse, error) {
	return csilapi.GetJobMetricsResponse{}, ErrUnimplemented("ReactorcideUi/get-job-metrics")
}

func (StubUi) GetPipelineDashboard(ctx context.Context, req csilapi.GetPipelineDashboardRequest) (csilapi.GetPipelineDashboardResponse, error) {
	return csilapi.GetPipelineDashboardResponse{}, ErrUnimplemented("ReactorcideUi/get-pipeline-dashboard")
}

func (StubUi) GetInfraDashboard(ctx context.Context, req csilapi.GetInfraDashboardRequest) (csilapi.GetInfraDashboardResponse, error) {
	return csilapi.GetInfraDashboardResponse{}, ErrUnimplemented("ReactorcideUi/get-infra-dashboard")
}

func (StubUi) GetUsageDashboard(ctx context.Context, req csilapi.GetUsageDashboardRequest) (csilapi.GetUsageDashboardResponse, error) {
	return csilapi.GetUsageDashboardResponse{}, ErrUnimplemented("ReactorcideUi/get-usage-dashboard")
}

func (StubUi) GetJobResourceHistory(ctx context.Context, req csilapi.GetJobResourceHistoryRequest) (csilapi.GetJobResourceHistoryResponse, error) {
	return csilapi.GetJobResourceHistoryResponse{}, ErrUnimplemented("ReactorcideUi/get-job-resource-history")
}

func (StubUi) ListJobs(ctx context.Context, req csilapi.ListJobsRequest) (csilapi.ListJobsResponse, error) {
	return csilapi.ListJobsResponse{}, ErrUnimplemented("ReactorcideUi/list-jobs")
}

func (StubUi) GetJob(ctx context.Context, req csilapi.GetJobRequest) (csilapi.GetJobResponse, error) {
	return csilapi.GetJobResponse{}, ErrUnimplemented("ReactorcideUi/get-job")
}

func (StubUi) ListWorkflows(ctx context.Context, req csilapi.ListWorkflowsRequest) (csilapi.ListWorkflowsResponse, error) {
	return csilapi.ListWorkflowsResponse{}, ErrUnimplemented("ReactorcideUi/list-workflows")
}

func (StubUi) GetWorkflow(ctx context.Context, req csilapi.GetWorkflowRequest) (csilapi.GetWorkflowResponse, error) {
	return csilapi.GetWorkflowResponse{}, ErrUnimplemented("ReactorcideUi/get-workflow")
}

func (StubUi) DescribeFormMetadata(ctx context.Context, req csilapi.DescribeFormMetadataRequest) (csilapi.DescribeFormMetadataResponse, error) {
	return csilapi.DescribeFormMetadataResponse{}, ErrUnimplemented("ReactorcideUi/describe-form-metadata")
}

func (StubUi) GetJobLogs(ctx context.Context, req csilapi.GetJobLogsRequest) (csilapi.GetJobLogsResponse, error) {
	return csilapi.GetJobLogsResponse{}, ErrUnimplemented("ReactorcideUi/get-job-logs")
}

func (StubUi) ListSchedules(ctx context.Context, req csilapi.ListSchedulesRequest) (csilapi.ListSchedulesResponse, error) {
	return csilapi.ListSchedulesResponse{}, ErrUnimplemented("ReactorcideUi/list-schedules")
}

func (StubUi) CreateSchedule(ctx context.Context, req csilapi.CreateScheduleRequest) (csilapi.CreateScheduleResponse, error) {
	return csilapi.CreateScheduleResponse{}, ErrUnimplemented("ReactorcideUi/create-schedule")
}

func (StubUi) UpdateSchedule(ctx context.Context, req csilapi.UpdateScheduleRequest) (csilapi.UpdateScheduleResponse, error) {
	return csilapi.UpdateScheduleResponse{}, ErrUnimplemented("ReactorcideUi/update-schedule")
}

func (StubUi) DeleteSchedule(ctx context.Context, req csilapi.DeleteScheduleRequest) (csilapi.DeleteScheduleResponse, error) {
	return csilapi.DeleteScheduleResponse{}, ErrUnimplemented("ReactorcideUi/delete-schedule")
}

func (StubUi) ListScheduleFires(ctx context.Context, req csilapi.ListScheduleFiresRequest) (csilapi.ListScheduleFiresResponse, error) {
	return csilapi.ListScheduleFiresResponse{}, ErrUnimplemented("ReactorcideUi/list-schedule-fires")
}

func (StubUi) GetEvent(ctx context.Context, req csilapi.GetEventRequest) (csilapi.GetEventResponse, error) {
	return csilapi.GetEventResponse{}, ErrUnimplemented("ReactorcideUi/get-event")
}

// WP2 principals.

func (StubUi) ListPrincipals(ctx context.Context, req csilapi.ListPrincipalsRequest) (csilapi.ListPrincipalsResponse, error) {
	return csilapi.ListPrincipalsResponse{}, ErrUnimplemented("ReactorcideUi/list-principals")
}

func (StubUi) GetPrincipal(ctx context.Context, req csilapi.GetPrincipalRequest) (csilapi.GetPrincipalResponse, error) {
	return csilapi.GetPrincipalResponse{}, ErrUnimplemented("ReactorcideUi/get-principal")
}

func (StubUi) CreateServicePrincipal(ctx context.Context, req csilapi.CreateServicePrincipalRequest) (csilapi.CreateServicePrincipalResponse, error) {
	return csilapi.CreateServicePrincipalResponse{}, ErrUnimplemented("ReactorcideUi/create-service-principal")
}

func (StubUi) SetPrincipalStatus(ctx context.Context, req csilapi.SetPrincipalStatusRequest) (csilapi.SetPrincipalStatusResponse, error) {
	return csilapi.SetPrincipalStatusResponse{}, ErrUnimplemented("ReactorcideUi/set-principal-status")
}

func (StubUi) LinkPrincipalIdentity(ctx context.Context, req csilapi.PrincipalIdentityRequest) (csilapi.PrincipalIdentityResponse, error) {
	return csilapi.PrincipalIdentityResponse{}, ErrUnimplemented("ReactorcideUi/link-principal-identity")
}

func (StubUi) UnlinkPrincipalIdentity(ctx context.Context, req csilapi.PrincipalIdentityRequest) (csilapi.PrincipalIdentityResponse, error) {
	return csilapi.PrincipalIdentityResponse{}, ErrUnimplemented("ReactorcideUi/unlink-principal-identity")
}

func (StubUi) SetPrincipalGroup(ctx context.Context, req csilapi.SetPrincipalGroupRequest) (csilapi.SetPrincipalGroupResponse, error) {
	return csilapi.SetPrincipalGroupResponse{}, ErrUnimplemented("ReactorcideUi/set-principal-group")
}

func (StubUi) IssuePrincipalToken(ctx context.Context, req csilapi.IssuePrincipalTokenRequest) (csilapi.IssuePrincipalTokenResponse, error) {
	return csilapi.IssuePrincipalTokenResponse{}, ErrUnimplemented("ReactorcideUi/issue-principal-token")
}

func (StubUi) RevokePrincipalToken(ctx context.Context, req csilapi.RevokePrincipalTokenRequest) (csilapi.RevokePrincipalTokenResponse, error) {
	return csilapi.RevokePrincipalTokenResponse{}, ErrUnimplemented("ReactorcideUi/revoke-principal-token")
}

func (StubUi) ResolvePrincipal(ctx context.Context, req csilapi.ResolvePrincipalRequest) (csilapi.ResolvePrincipalResponse, error) {
	return csilapi.ResolvePrincipalResponse{}, ErrUnimplemented("ReactorcideUi/resolve-principal")
}

func (StubUi) RerunWorkflow(ctx context.Context, req csilapi.RerunWorkflowRequest) (csilapi.RerunWorkflowResponse, error) {
	return csilapi.RerunWorkflowResponse{}, ErrUnimplemented("ReactorcideUi/rerun-workflow")
}

func (StubUi) StartRun(ctx context.Context, req csilapi.StartRunRequest) (csilapi.StartRunResponse, error) {
	return csilapi.StartRunResponse{}, ErrUnimplemented("ReactorcideUi/start-run")
}

func (StubUi) GetRequiredSet(ctx context.Context, req csilapi.GetRequiredSetRequest) (csilapi.GetRequiredSetResponse, error) {
	return csilapi.GetRequiredSetResponse{}, ErrUnimplemented("ReactorcideUi/get-required-set")
}

func (StubUi) SetRequiredSetEnabled(ctx context.Context, req csilapi.SetRequiredSetEnabledRequest) (csilapi.SetRequiredSetEnabledResponse, error) {
	return csilapi.SetRequiredSetEnabledResponse{}, ErrUnimplemented("ReactorcideUi/set-required-set-enabled")
}

func (StubUi) SetRequiredSetApprovers(ctx context.Context, req csilapi.SetRequiredSetApproversRequest) (csilapi.GetRequiredSetResponse, error) {
	return csilapi.GetRequiredSetResponse{}, ErrUnimplemented("ReactorcideUi/set-required-set-approvers")
}

func (StubUi) ProposeRequiredSetChange(ctx context.Context, req csilapi.ProposeRequiredSetChangeRequest) (csilapi.ProposeRequiredSetChangeResponse, error) {
	return csilapi.ProposeRequiredSetChangeResponse{}, ErrUnimplemented("ReactorcideUi/propose-required-set-change")
}

func (StubUi) DecideRequiredSetProposal(ctx context.Context, req csilapi.DecideRequiredSetProposalRequest) (csilapi.DecideRequiredSetProposalResponse, error) {
	return csilapi.DecideRequiredSetProposalResponse{}, ErrUnimplemented("ReactorcideUi/decide-required-set-proposal")
}

func (StubUi) QuarantineRequiredWorkflow(ctx context.Context, req csilapi.QuarantineRequiredWorkflowRequest) (csilapi.QuarantineRequiredWorkflowResponse, error) {
	return csilapi.QuarantineRequiredWorkflowResponse{}, ErrUnimplemented("ReactorcideUi/quarantine-required-workflow")
}

func (StubUi) UnquarantineRequiredWorkflow(ctx context.Context, req csilapi.UnquarantineRequiredWorkflowRequest) (csilapi.UnquarantineRequiredWorkflowResponse, error) {
	return csilapi.UnquarantineRequiredWorkflowResponse{}, ErrUnimplemented("ReactorcideUi/unquarantine-required-workflow")
}

func (StubUi) ListPriorityLanes(ctx context.Context, req csilapi.ListPriorityLanesRequest) (csilapi.ListPriorityLanesResponse, error) {
	return csilapi.ListPriorityLanesResponse{}, ErrUnimplemented("ReactorcideUi/list-priority-lanes")
}

func (StubUi) PutPriorityLane(ctx context.Context, req csilapi.PutPriorityLaneRequest) (csilapi.PutPriorityLaneResponse, error) {
	return csilapi.PutPriorityLaneResponse{}, ErrUnimplemented("ReactorcideUi/put-priority-lane")
}

func (StubUi) DeletePriorityLane(ctx context.Context, req csilapi.DeletePriorityLaneRequest) (csilapi.DeletePriorityLaneResponse, error) {
	return csilapi.DeletePriorityLaneResponse{}, ErrUnimplemented("ReactorcideUi/delete-priority-lane")
}

func (StubUi) ExplainPriority(ctx context.Context, req csilapi.ExplainPriorityRequest) (csilapi.ExplainPriorityResponse, error) {
	return csilapi.ExplainPriorityResponse{}, ErrUnimplemented("ReactorcideUi/explain-priority")
}

func (StubUi) SetGroupPriorityShift(ctx context.Context, req csilapi.SetGroupPriorityShiftRequest) (csilapi.SetGroupPriorityShiftResponse, error) {
	return csilapi.SetGroupPriorityShiftResponse{}, ErrUnimplemented("ReactorcideUi/set-group-priority-shift")
}

func (StubUi) ListRefClassRules(ctx context.Context, req csilapi.ListRefClassRulesRequest) (csilapi.ListRefClassRulesResponse, error) {
	return csilapi.ListRefClassRulesResponse{}, ErrUnimplemented("ReactorcideUi/list-ref-class-rules")
}

func (StubUi) PutRefClassRule(ctx context.Context, req csilapi.PutRefClassRuleRequest) (csilapi.PutRefClassRuleResponse, error) {
	return csilapi.PutRefClassRuleResponse{}, ErrUnimplemented("ReactorcideUi/put-ref-class-rule")
}

func (StubUi) DeleteRefClassRule(ctx context.Context, req csilapi.DeleteRefClassRuleRequest) (csilapi.DeleteRefClassRuleResponse, error) {
	return csilapi.DeleteRefClassRuleResponse{}, ErrUnimplemented("ReactorcideUi/delete-ref-class-rule")
}

func (StubUi) ExplainRefClasses(ctx context.Context, req csilapi.ExplainRefClassesRequest) (csilapi.ExplainRefClassesResponse, error) {
	return csilapi.ExplainRefClassesResponse{}, ErrUnimplemented("ReactorcideUi/explain-ref-classes")
}

func (StubUi) ListFederationIssuers(ctx context.Context, req csilapi.ListFederationIssuersRequest) (csilapi.ListFederationIssuersResponse, error) {
	return csilapi.ListFederationIssuersResponse{}, ErrUnimplemented("ReactorcideUi/list-federation-issuers")
}

func (StubUi) SaveFederationIssuer(ctx context.Context, req csilapi.SaveFederationIssuerRequest) (csilapi.SaveFederationIssuerResponse, error) {
	return csilapi.SaveFederationIssuerResponse{}, ErrUnimplemented("ReactorcideUi/save-federation-issuer")
}

func (StubUi) DeleteFederationIssuer(ctx context.Context, req csilapi.DeleteFederationIssuerRequest) (csilapi.DeleteFederationIssuerResponse, error) {
	return csilapi.DeleteFederationIssuerResponse{}, ErrUnimplemented("ReactorcideUi/delete-federation-issuer")
}

func (StubUi) SaveFederationMapping(ctx context.Context, req csilapi.SaveFederationMappingRequest) (csilapi.SaveFederationMappingResponse, error) {
	return csilapi.SaveFederationMappingResponse{}, ErrUnimplemented("ReactorcideUi/save-federation-mapping")
}

func (StubUi) DeleteFederationMapping(ctx context.Context, req csilapi.DeleteFederationMappingRequest) (csilapi.DeleteFederationMappingResponse, error) {
	return csilapi.DeleteFederationMappingResponse{}, ErrUnimplemented("ReactorcideUi/delete-federation-mapping")
}

func (StubUi) GetShedState(ctx context.Context, req csilapi.GetShedStateRequest) (csilapi.GetShedStateResponse, error) {
	return csilapi.GetShedStateResponse{}, ErrUnimplemented("ReactorcideUi/get-shed-state")
}

func (StubUi) SetShedLevel(ctx context.Context, req csilapi.SetShedLevelRequest) (csilapi.SetShedLevelResponse, error) {
	return csilapi.SetShedLevelResponse{}, ErrUnimplemented("ReactorcideUi/set-shed-level")
}

func (StubUi) ListEventSubscriptions(ctx context.Context, req csilapi.ListEventSubscriptionsRequest) (csilapi.ListEventSubscriptionsResponse, error) {
	return csilapi.ListEventSubscriptionsResponse{}, ErrUnimplemented("ReactorcideUi/list-event-subscriptions")
}

func (StubUi) GetEventSubscription(ctx context.Context, req csilapi.GetEventSubscriptionRequest) (csilapi.GetEventSubscriptionResponse, error) {
	return csilapi.GetEventSubscriptionResponse{}, ErrUnimplemented("ReactorcideUi/get-event-subscription")
}

func (StubUi) CreateEventSubscription(ctx context.Context, req csilapi.CreateEventSubscriptionRequest) (csilapi.CreateEventSubscriptionResponse, error) {
	return csilapi.CreateEventSubscriptionResponse{}, ErrUnimplemented("ReactorcideUi/create-event-subscription")
}

func (StubUi) UpdateEventSubscription(ctx context.Context, req csilapi.UpdateEventSubscriptionRequest) (csilapi.UpdateEventSubscriptionResponse, error) {
	return csilapi.UpdateEventSubscriptionResponse{}, ErrUnimplemented("ReactorcideUi/update-event-subscription")
}

func (StubUi) DeleteEventSubscription(ctx context.Context, req csilapi.DeleteEventSubscriptionRequest) (csilapi.DeleteEventSubscriptionResponse, error) {
	return csilapi.DeleteEventSubscriptionResponse{}, ErrUnimplemented("ReactorcideUi/delete-event-subscription")
}

func (StubUi) ListEventDeliveries(ctx context.Context, req csilapi.ListEventDeliveriesRequest) (csilapi.ListEventDeliveriesResponse, error) {
	return csilapi.ListEventDeliveriesResponse{}, ErrUnimplemented("ReactorcideUi/list-event-deliveries")
}

func (StubUi) GetEventDelivery(ctx context.Context, req csilapi.GetEventDeliveryRequest) (csilapi.GetEventDeliveryResponse, error) {
	return csilapi.GetEventDeliveryResponse{}, ErrUnimplemented("ReactorcideUi/get-event-delivery")
}

func (StubUi) ReplayEventDelivery(ctx context.Context, req csilapi.ReplayEventDeliveryRequest) (csilapi.ReplayEventDeliveryResponse, error) {
	return csilapi.ReplayEventDeliveryResponse{}, ErrUnimplemented("ReactorcideUi/replay-event-delivery")
}

func (StubUi) TestEventSubscription(ctx context.Context, req csilapi.TestEventSubscriptionRequest) (csilapi.TestEventSubscriptionResponse, error) {
	return csilapi.TestEventSubscriptionResponse{}, ErrUnimplemented("ReactorcideUi/test-event-subscription")
}
