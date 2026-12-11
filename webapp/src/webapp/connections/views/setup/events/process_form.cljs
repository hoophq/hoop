(ns webapp.connections.views.setup.events.process-form
  (:require
   [clojure.string :as str]
   [webapp.resources.helpers :as helpers :refer [get-secret-prefix]]
   [webapp.resources.constants :refer [http-proxy-subtypes]]
   [webapp.resources.setup.events.process-form :as resource-process-form]
   [webapp.connections.views.setup.connection-method :as connection-method]))

(defn process-http-headers
  "Process HTTP headers by adding HEADER_ prefix to each key"
  [headers connection-method secrets-provider]
  (mapv (fn [{:keys [key value]}]
          {:key (str "HEADER_" key)
           :value (resource-process-form/extract-value value connection-method (keyword key) secrets-provider)})
        headers))

(defn claude-code-vertex-remote-url
  "Builds the Google Vertex AI host the agent proxies claude-code traffic to,
  from the configured GCP region. A blank or \"global\" region resolves to the
  global endpoint; any other region uses the regional endpoint. The hostname
  pattern matches Vertex AI's documented endpoints."
  [region]
  (let [r (str/trim (or region ""))]
    (if (or (str/blank? r) (= r "global"))
      "https://aiplatform.googleapis.com"
      (str "https://" r "-aiplatform.googleapis.com"))))

;; Create a new connection
(defn get-api-connection-type [ui-type subtype]
  (cond
    (or (= subtype "ssh")
        (= subtype "ssh-local")
        (= subtype "git")
        (= subtype "github")) "application"
    :else (case ui-type
            "network" "application"
            "server" "custom"
            "database" "database"
            "custom" "custom"
            "httpproxy" "httpproxy"
            "application" "application")))

(defn tags-array->map
  "Convert an array of tags [{:key k :value v}] to a map {k v}
   Ignores tags with empty keys or values"
  [tags]
  (reduce (fn [acc {:keys [key value]}]
            (if (and key
                     (not (str/blank? (if (string? key) key (str key))))
                     value
                     (not (str/blank? (if (string? value) value (str value)))))
              (assoc acc key (or value ""))
              acc))
          {}
          tags))

(defn filter-valid-tags
  "Remove tags que possuem key ou value vazios"
  [tags]
  (filterv (fn [{:keys [key value]}]
             (and key
                  (not (str/blank? (if (string? key) key (str key))))
                  value
                  (not (str/blank? (if (string? value) value (str value))))))
           tags))

(defn process-payload [db & [resource-name]]
  (let [ui-type (get-in db [:connection-setup :type])
        connection-subtype (get-in db [:connection-setup :subtype])
        is-http-proxy-subtype? (contains? http-proxy-subtypes connection-subtype)
        api-type (get-api-connection-type ui-type connection-subtype)
        ;; Local SSH connections run the session on the agent host itself: they
        ;; carry no credentials and are sent with the wire subtype "ssh-local".
        ssh-connection-type (get-in db [:connection-setup :ssh-connection-type] "proxy")
        local-ssh? (and (= connection-subtype "ssh") (= ssh-connection-type "local"))
        connection-name (get-in db [:connection-setup :name])
        selected-attributes (get-in db [:connection-setup :attributes :selected] [])
        agent-id (get-in db [:connection-setup :agent-id])
        old-tags (get-in db [:connection-setup :old-tags] [])
        tags-array (get-in db [:connection-setup :tags :data] [])
        filtered-tags (filter-valid-tags tags-array)
        tags (tags-array->map filtered-tags)
        config (get-in db [:connection-setup :config])
        env-vars-committed (get-in db [:connection-setup :credentials :environment-variables] [])
        env-current-key (get-in db [:connection-setup :credentials :current-key])
        env-current-value-map (get-in db [:connection-setup :credentials :current-value])
        env-current-value (if (map? env-current-value-map)
                            (:value env-current-value-map)
                            env-current-value-map)
        env-vars (if (and (not (str/blank? env-current-key))
                          (not (str/blank? env-current-value)))
                   (conj env-vars-committed {:key env-current-key :value env-current-value-map})
                   env-vars-committed)
        config-files-committed (get-in db [:connection-setup :credentials :configuration-files] [])
        current-file-name (get-in db [:connection-setup :credentials :current-file-name])
        current-file-content (get-in db [:connection-setup :credentials :current-file-content])
        config-files (if (and (not (str/blank? current-file-name))
                              (not (str/blank? current-file-content)))
                       (conj config-files-committed {:key current-file-name :value current-file-content})
                       config-files-committed)
        review-groups (get-in config [:review-groups])
        min-review-approvals (get-in config [:min-review-approvals])
        force-approve-groups (get-in config [:force-approve-groups])
        access-max-duration (get-in config [:access-max-duration])
        data-masking-types (get-in config [:data-masking-types])
        access-modes (get-in config [:access-modes])
        guardrails (get-in db [:connection-setup :config :guardrails])
        jira-template-id (get-in db [:connection-setup :config :jira-template-id])
        metadata-credentials (get-in db [:connection-setup :metadata-credentials])
        connection-method (get-in db [:connection-setup :connection-method] "manual-input")
        secrets-provider (get-in db [:connection-setup :secrets-manager-provider] "vault-kv1")
        all-env-vars (cond
                       (= connection-subtype "kubernetes-token")
                       (let [kubernetes-token (get-in db [:connection-setup :kubernetes-token])
                             cluster-url-value (get kubernetes-token :cluster_url)
                             auth-value (get kubernetes-token :authorization)
                             insecure-value (get kubernetes-token :insecure)
                             cluster-url (resource-process-form/extract-value cluster-url-value connection-method :cluster_url secrets-provider)
                             auth (resource-process-form/extract-value auth-value connection-method :authorization secrets-provider)
                             auth-source (if (map? auth-value)
                                           (:source auth-value)
                                           (when (= connection-method "secrets-manager")
                                             secrets-provider))
                             is-manual-input? (= auth-source "manual-input")
                             auth-with-bearer (if is-manual-input?
                                                (if (str/starts-with? auth "Bearer ")
                                                  auth
                                                  (str "Bearer " auth))
                                                auth)
                             kubernetes-token-env-vars (filterv #(not (str/blank? (:value %)))
                                                                [{:key "REMOTE_URL" :value cluster-url}
                                                                 {:key "HEADER_AUTHORIZATION" :value auth-with-bearer}
                                                                 {:key "INSECURE" :value (if (map? insecure-value)
                                                                                           (:value insecure-value)
                                                                                           (str insecure-value))}])]
                         kubernetes-token-env-vars)

                       (and (or (= ui-type "custom") (= ui-type "database"))
                            connection-subtype
                            (not= connection-subtype "linux-vm")
                            (seq metadata-credentials))
                       (let [connection-method (get-in db [:connection-setup :connection-method] "manual-input")
                             is-aws-iam-role? (= connection-method "aws-iam-role")
                             ;; For AWS IAM Role, always ensure PASS field is set to "authtoken"
                             metadata-credentials-with-pass (if is-aws-iam-role?
                                                              (let [pass-key (or (first (filter #(= (str/lower-case (name %)) "pass") (keys metadata-credentials)))
                                                                                 "PASS")]
                                                                (assoc (or metadata-credentials {}) pass-key {:value "authtoken" :source "aws-iam-role"}))
                                                              metadata-credentials)
                             credentials-as-env-vars (mapv (fn [[field-key field-value]]
                                                             (let [{:keys [value source]} (connection-method/normalize-credential-value field-value)
                                                                   field-key-lower (str/lower-case (name field-key))
                                                                   is-user-or-pass? (or (= field-key-lower "user") (= field-key-lower "pass"))
                                                                   prefix (when source (get-secret-prefix source))
                                                                   final-value (cond
                                                                                 ;; AWS IAM Role: apply _aws_iam_rds: prefix to user/pass
                                                                                 (and is-aws-iam-role? is-user-or-pass?)
                                                                                 (str "_aws_iam_rds:" value)
                                                                                 ;; For non-AWS IAM Role, apply prefix if present
                                                                                 (and (not is-aws-iam-role?) (seq prefix))
                                                                                 (str prefix value)
                                                                                 :else
                                                                                 value)]
                                                               {:key (name field-key)
                                                                :value final-value}))
                                                           (seq metadata-credentials-with-pass))]
                         credentials-as-env-vars)

                       (= connection-subtype "tcp")
                       (let [network-credentials (get-in db [:connection-setup :network-credentials])
                             host-value (get network-credentials :host)
                             port-value (get network-credentials :port)
                             host (resource-process-form/extract-value host-value connection-method :host secrets-provider)
                             port (resource-process-form/extract-value port-value connection-method :port secrets-provider)
                             tcp-env-vars (filterv #(not (str/blank? (:value %)))
                                                   [{:key "HOST" :value host}
                                                    {:key "PORT" :value port}])
                             processed-env-vars (mapv (fn [{:keys [key value]}]
                                                        {:key key
                                                         :value (resource-process-form/extract-value value connection-method (keyword key) secrets-provider)})
                                                      env-vars)]
                         (concat tcp-env-vars processed-env-vars))

                       is-http-proxy-subtype?
                       (let [;; Claude Code uses claude-code-credentials, other http proxies use network-credentials
                             credentials (if (= connection-subtype "claude-code")
                                           (get-in db [:connection-setup :claude-code-credentials])
                                           (get-in db [:connection-setup :network-credentials]))
                             remote-url-value (get credentials :remote_url)
                             insecure-value (get credentials :insecure)
                             remote-url (resource-process-form/extract-value remote-url-value connection-method :remote_url secrets-provider)
                             insecure-str (if (map? insecure-value)
                                            (:value insecure-value)
                                            (if (boolean? insecure-value)
                                              (str insecure-value)
                                              (if insecure-value "true" "false")))

                             ;; For claude-code, the emitted env vars depend on
                             ;; the provider: the Anthropic API key path uses a
                             ;; static HEADER_X_API_KEY, while the Google Vertex
                             ;; AI path stores a service-account key (the agent
                             ;; mints the upstream bearer) and derives REMOTE_URL
                             ;; from the GCP region.
                             claude-code-provider (let [p (get credentials :provider)]
                                                    (if (map? p) (:value p) (or p "anthropic")))
                             base-env-vars (if (= connection-subtype "claude-code")
                                             (if (= claude-code-provider "vertex")
                                               (let [region (resource-process-form/extract-value (get credentials :GCP_REGION) connection-method :GCP_REGION secrets-provider)
                                                     project (resource-process-form/extract-value (get credentials :GCP_PROJECT_ID) connection-method :GCP_PROJECT_ID secrets-provider)
                                                     sa-json (resource-process-form/extract-value (get credentials :GCP_SERVICE_ACCOUNT_JSON) connection-method :GCP_SERVICE_ACCOUNT_JSON secrets-provider)]
                                                 (filterv #(not (str/blank? (:value %)))
                                                          [{:key "REMOTE_URL" :value (claude-code-vertex-remote-url region)}
                                                           {:key "GCP_SERVICE_ACCOUNT_JSON" :value sa-json}
                                                           {:key "GCP_PROJECT_ID" :value project}
                                                           {:key "GCP_REGION" :value region}
                                                           {:key "INSECURE" :value insecure-str}]))
                                               (let [api-key-value (get credentials :HEADER_X_API_KEY)
                                                     api-key (resource-process-form/extract-value api-key-value connection-method :HEADER_X_API_KEY secrets-provider)]
                                                 (filterv #(not (str/blank? (:value %)))
                                                          [{:key "REMOTE_URL" :value remote-url}
                                                           {:key "HEADER_X_API_KEY" :value api-key}
                                                           {:key "INSECURE" :value insecure-str}])))
                                             ;; MCP (and any http proxy) keeps its Authorization
                                             ;; token in network-credentials, not the headers list,
                                             ;; so it is not shown/edited as a plain header. Emit it
                                             ;; here; absent for generic proxies so it filters out.
                                             (let [auth-value (get credentials :HEADER_AUTHORIZATION)
                                                   auth (resource-process-form/extract-value auth-value connection-method :HEADER_AUTHORIZATION secrets-provider)]
                                               (filterv #(not (str/blank? (:value %)))
                                                        [{:key "REMOTE_URL" :value remote-url}
                                                         {:key "HEADER_AUTHORIZATION" :value auth}
                                                         {:key "INSECURE" :value insecure-str}])))

                             headers (get-in db [:connection-setup :credentials :environment-variables] [])
                             processed-headers (process-http-headers headers connection-method secrets-provider)]
                         (concat base-env-vars processed-headers))

                       (or (= connection-subtype "ssh")
                           (= connection-subtype "git")
                           (= connection-subtype "github"))
                       (let [ssh-credentials (get-in db [:connection-setup :ssh-credentials])
                             host-value (get ssh-credentials "host")
                             port-value (get ssh-credentials "port")
                             user-value (get ssh-credentials "user")
                             pass-value (get ssh-credentials "pass")
                             keys-value (get ssh-credentials "authorized_server_keys")
                             ssh-env-vars (filterv #(not (str/blank? (:value %)))
                                                   [{:key "HOST" :value (resource-process-form/extract-value host-value connection-method "host" secrets-provider)}
                                                    {:key "PORT" :value (resource-process-form/extract-value port-value connection-method "port" secrets-provider)}
                                                    {:key "USER" :value (resource-process-form/extract-value user-value connection-method "user" secrets-provider)}
                                                    {:key "PASS" :value (resource-process-form/extract-value pass-value connection-method "pass" secrets-provider)}
                                                    {:key "AUTHORIZED_SERVER_KEYS" :value (resource-process-form/extract-value keys-value connection-method "authorized_server_keys" secrets-provider)}])]
                         ;; Local SSH carries no credentials — drop any host/user/
                         ;; pass/key that may linger in the form from a prior proxy
                         ;; selection.
                         (if local-ssh? env-vars (concat ssh-env-vars env-vars)))

                       :else (mapv (fn [{:keys [key value]}]
                                     {:key key
                                      :value (resource-process-form/extract-value value connection-method (keyword key) secrets-provider)})
                                   env-vars))

        secret (clj->js
                (merge
                 (helpers/config->json all-env-vars "envvar:" connection-subtype)
                 (when (seq config-files)
                   (helpers/config->json config-files "filesystem:"))))

        mandatory-metadata-fields (->> (get-in config [:mandatory-metadata-fields] [])
                                       (filterv #(not (str/blank? %))))

        guardrails-processed (mapv #(get % "value") guardrails)
        jira-template-id-processed (when jira-template-id
                                     (get jira-template-id "value"))

        default-access-modes {:runbooks true :native true :web true}
        effective-access-modes (merge default-access-modes access-modes)

        default-database-schema true
        effective-database-schema (if (nil? (:database-schema config))
                                    default-database-schema
                                    (:database-schema config))

        command-string (get-in db [:connection-setup :command])
        command-args (get-in db [:connection-setup :command-args] [])
        command-args-from-metadata (get-in db [:connection-setup :metadata-command-args] [])
        command-array (if (seq command-args)
                        (mapv #(get % "value") command-args)

                        ;; Deprecated
                        (when-not (empty? command-string)
                          (or (re-seq #"'.*?'|\".*?\"|\S+|\t" command-string) [])))
        resource-subtype-override (get-in db [:connection-setup :resource-subtype-override])
        effective-subtype (cond
                            (and (= ui-type "custom")
                                 resource-subtype-override
                                 (seq resource-subtype-override))
                            resource-subtype-override

                            local-ssh? "ssh-local"

                            :else connection-subtype)
        ;; An MCP Gateway connection is edited through the CREATE form
        ;; (roles-step/mcpproxy-role-form) against a role at
        ;; [:resource-setup :roles 0], so its secret and command come from the
        ;; create-flow builder too. Nothing else can: this subtype's env vars
        ;; are settings the agent parses (MCP_TRANSPORT, MCP_AUTH, the tool
        ;; policy) plus a stdio command that belongs in the command array,
        ;; while the generic httpproxy branch below re-emits every env var as
        ;; an HTTP header. One save through that branch renames MCP_TRANSPORT
        ;; to HEADER_MCP_TRANSPORT and the agent then refuses the connection.
        mcpproxy? (= effective-subtype "mcpproxy")
        mcpproxy-role (when mcpproxy?
                        (get-in db [:resource-setup :roles 0]))
        payload {:type api-type
                 :subtype effective-subtype
                 :name connection-name
                 :resource_name resource-name
                 :agent_id agent-id
                 :attributes selected-attributes
                 :connection_tags tags
                 :tags old-tags
                 :secret (if mcpproxy?
                           (resource-process-form/process-role-secret mcpproxy-role)
                           secret)
                 :command (cond
                            (= api-type "database") []
                            mcpproxy? (vec (resource-process-form/mcpproxy-stdio-command
                                            effective-subtype (:credentials mcpproxy-role)))
                            (seq command-args-from-metadata) command-args-from-metadata
                            :else
                            command-array)
                 :guardrail_rules guardrails-processed
                 :jira_issue_template_id jira-template-id-processed
                 :mandatory_metadata_fields mandatory-metadata-fields
                 :access_schema (or (when (or (= api-type "database")
                                              (= connection-subtype "dynamodb")
                                              (= connection-subtype "cloudwatch"))
                                      (if effective-database-schema
                                        "enabled"
                                        "disabled"))
                                    "disabled")
                 :access_mode_runbooks (if (:runbooks effective-access-modes) "enabled" "disabled")
                 :access_mode_exec (if (:web effective-access-modes) "enabled" "disabled")
                 :access_mode_connect (if (:native effective-access-modes) "enabled" "disabled")
                 :redact_enabled true
                 :redact_types (if (:data-masking config)
                                 (mapv #(get % "value") data-masking-types)
                                 [])
                 :reviewers (when (and (:review config) (seq review-groups))
                              (mapv #(get % "value") review-groups))
                 :min_review_approvals (when (and (:review config) min-review-approvals)
                                         min-review-approvals)
                 :force_approve_groups (when (and (:review config) (seq force-approve-groups))
                                         (mapv #(get % "value") force-approve-groups))
                 :access_max_duration (when access-max-duration
                                        (if (number? access-max-duration)
                                          access-max-duration
                                          (js/parseInt access-max-duration 10)))}
        ;; An MCP Gateway connection re-authorized on this screen carries the
        ;; flow id so the gateway adopts that login into a durable grant. The
        ;; header alone would go stale at the provider's TTL. It rides on the
        ;; hydrated role, because the widget that produced it is the create
        ;; form's, writing to the create flow's OAuth state.
        mcp-flow-id (get-in mcpproxy-role [:mcp-oauth :flow-id])]

    (cond-> payload
      (and mcpproxy? (not (str/blank? mcp-flow-id)))
      (assoc :mcp_oauth_flow_id mcp-flow-id))))

