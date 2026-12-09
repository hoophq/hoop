// Single source of truth for documentation URLs — mirrors webapp/src/webapp/config.cljs docs-url
export const docsUrl = {
  concepts: {
    agents: 'https://hoop.dev/docs/concepts/agents',
    connections: 'https://hoop.dev/docs/concepts/connections',
  },
  features: {
    runbooks: 'https://hoop.dev/docs/learn/features/runbooks',
    sessionRecording: 'https://hoop.dev/docs/learn/features/session-recording',
    aiDatamasking: 'https://hoop.dev/docs/learn/features/ai-data-masking',
    aiSessionAnalyzer: 'https://hoop.dev/docs/learn/features/ai-session-analyzer',
    attributes: 'https://hoop.dev/docs/learn/features/attributes',
    accessControl: 'https://hoop.dev/docs/learn/features/access-control',
    // Not in config.cljs — the CLJS access request page linked to :reviews
    // for want of a better key. Don't delete this as mirror drift.
    accessRequests: 'https://hoop.dev/docs/learn/features/access-requests/action',
    reviews: 'https://hoop.dev/docs/learn/features/reviews/overview',
    jitReviews: 'https://hoop.dev/docs/learn/features/reviews/jit-reviews',
    commandReviews: 'https://hoop.dev/docs/learn/features/reviews/command-reviews',
    guardrails: 'https://hoop.dev/docs/learn/features/guardrails',
    mcpServer: 'https://hoop.dev/docs/learn/features/mcp-server',
  },
  introduction: {
    gettingStarted: 'https://hoop.dev/docs/introduction/getting-started',
  },
  quickstart: {
    databases: 'https://hoop.dev/docs/quickstart/databases',
    cloudServices: 'https://hoop.dev/docs/quickstart/cloud-services',
    webApplications: 'https://hoop.dev/docs/quickstart/web-applications',
    developmentEnvironments: 'https://hoop.dev/docs/quickstart/development-environments',
    ssh: 'https://hoop.dev/docs/quickstart/ssh',
  },
  sidecar: {
    getStarted: 'https://hoop.dev/docs/setup/configuration/hoop-sidecar/get-started',
    configFile: 'https://hoop.dev/docs/setup/configuration/hoop-sidecar/config-file',
    // The handshake, and how to issue a token for a sidecar.
    connectToControlPlane: 'https://hoop.dev/docs/control-plane/connect-sidecar',
    // The Helm chart's controlPlane values, for a sidecar already on Kubernetes.
    kubernetesControlPlane: 'https://hoop.dev/docs/install/kubernetes#control-plane',
    // The full Deployment and ConfigMap, for Kubernetes without the chart.
    kubernetesManifest: 'https://hoop.dev/docs/install/kubernetes#running-as-sidecar',
    containerImages: 'https://hoop.dev/docs/install/container-images',
    // The two rule vocabularies a control plane distributes with a docs
    // button. They are the SIDECAR's, not the gateway's: features.guardrails
    // and features.aiDatamasking above document a different implementation.
    policyRules: 'https://hoop.dev/docs/setup/configuration/hoop-sidecar/policy-rules',
    // The sidecar's per-listener analyzer, not the gateway's (features.aiSessionAnalyzer).
    aiAnalyzer: 'https://hoop.dev/docs/setup/configuration/hoop-sidecar/risk-analysis',
    dataMasking: 'https://hoop.dev/docs/features/data-masking',
  },
  controlPlane: {
    // The Slack app, the channels per listener and the approver match.
    slack: 'https://hoop.dev/docs/control-plane/slack',
  },
  setup: {
    agents: 'https://hoop.dev/docs/setup/agents',
    architecture: 'https://hoop.dev/docs/setup/architecture',
    deployment: {
      overview: 'https://hoop.dev/docs/setup/deployment',
      kubernetes: 'https://hoop.dev/docs/setup/deployment/kubernetes',
      docker: 'https://hoop.dev/docs/setup/deployment/docker-compose',
      aws: 'https://hoop.dev/docs/setup/deployment/AWS',
      onPremises: 'https://hoop.dev/docs/setup/deployment/on-premises',
    },
    configuration: {
      overview: 'https://hoop.dev/docs/setup/configuration',
      environmentVariables: 'https://hoop.dev/docs/setup/configuration/environment-variables',
      reverseProxy: 'https://hoop.dev/docs/setup/configuration/reverse-proxy',
      identityProviders: 'https://hoop.dev/docs/setup/configuration/idp/get-started',
      secretsManager: 'https://hoop.dev/docs/setup/configuration/secrets-manager-configuration',
      aiDataMasking: 'https://hoop.dev/docs/setup/configuration/ai-data-masking',
      rdsIamAuth: 'https://hoop.dev/docs/setup/configuration/rds-iam-auth',
    },
    apis: {
      apiKeys: 'https://hoop.dev/docs/setup/apis/api-key#api-key',
      overview: 'https://hoop.dev/docs/setup/apis',
    },
    licenseManagement: 'https://hoop.dev/docs/setup/license-management',
  },
  clients: {
    webApp: {
      overview: 'https://hoop.dev/docs/clients/webapp/overview',
      creatingConnection: 'https://hoop.dev/docs/clients/webapp/creating-connection',
      managingAccess: 'https://hoop.dev/docs/clients/webapp/managing-access',
      userManagement: 'https://hoop.dev/docs/clients/webapp/managing-access',
      monitoringSessions: 'https://hoop.dev/docs/clients/webapp/monitoring-sessions',
    },
    commandLine: {
      overview: 'https://hoop.dev/docs/clients/cli',
      windows: 'https://hoop.dev/docs/clients/cli#windows',
      macos: 'https://hoop.dev/docs/clients/cli#mac-os',
      linux: 'https://hoop.dev/docs/clients/cli#linux',
      managingConfiguration: 'https://hoop.dev/docs/clients/cli#managing-configuration',
    },
  },
  integrations: {
    slack: 'https://hoop.dev/docs/integrations/slack',
    teams: 'https://hoop.dev/docs/integrations/teams',
    jira: 'https://hoop.dev/docs/integrations/jira',
    svix: 'https://hoop.dev/docs/integrations/svix',
    awsConnect: 'https://hoop.dev/docs/integrations/aws',
  },
}
