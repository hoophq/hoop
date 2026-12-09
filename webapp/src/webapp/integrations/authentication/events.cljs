(ns webapp.integrations.authentication.events
  (:require
   [clojure.string :as cs]
   [re-frame.core :as rf]))

;; Get authentication configuration
(rf/reg-event-fx
 :authentication->get-config
 (fn [{:keys [db]} _]
   {:db (assoc-in db [:authentication :status] :loading)
    :fx [[:dispatch [:fetch {:method "GET"
                             :uri "/serverconfig/auth"
                             :on-success #(rf/dispatch [:authentication->get-config-success %])
                             :on-failure #(rf/dispatch [:authentication->get-config-failure %])}]]]}))

(rf/reg-event-db
 :authentication->get-config-success
 (fn [db [_ data]]
   (let [mapped-data (-> data
                         ;; Map API fields to UI structure
                         (assoc :auth-method (if (contains? #{"oidc" "saml"} (:auth_method data)) "identity-provider" "local"))
                         (assoc :protocol (if (contains? #{"oidc" "saml"} (:auth_method data))
                                            (:auth_method data)
                                            "oidc"))
                         (assoc :selected-provider (if (not (cs/blank? (:provider_name data)))
                                                     (:provider_name data)
                                                     "other"))
                         (assoc :config (merge
                                         {:client-id (:client_id (:oidc_config data))
                                          :client-auth (if (cs/blank? (:client_assertion_file (:oidc_config data)))
                                                         "secret"
                                                         "federated-token")
                                          :client-secret (:client_secret (:oidc_config data))
                                          :client-assertion-file (:client_assertion_file (:oidc_config data))
                                          :custom-scopes (:scopes (:oidc_config data))
                                          :audience (:audience (:oidc_config data))
                                          :groups-claim (:groups_claim (:oidc_config data))
                                          :issuer-url (:issuer_url (:oidc_config data))}))
                         (assoc :saml-config {:idp-metadata-url (:idp_metadata_url (:saml_config data))
                                              :groups-claim (:groups_claim (:saml_config data))})
                         (assoc :advanced {:admin-role (:admin_role_name data)
                                           :auditor-role (:auditor_role_name data)
                                           :api-key {:secret (:api_key data)
                                                     :newly-generated? false}
                                           :local-auth-enabled (= (:webapp_users_management_status data) "active")}))]
     (-> db
         (assoc-in [:authentication :status] :success)
         (assoc-in [:authentication :data] mapped-data)))))

(rf/reg-event-fx
 :authentication->get-config-failure
 (fn [{:keys [db]} [_ error]]
   {:db (assoc-in db [:authentication :status] :error)
    :fx [[:dispatch [:show-snackbar {:level :error
                                     :text "Failed to load authentication configuration"
                                     :details error}]]]}))

;; Update authentication method
(rf/reg-event-db
 :authentication->set-auth-method
 (fn [db [_ method]]
   (assoc-in db [:authentication :data :auth-method] method)))

;; Update selected provider
(rf/reg-event-db
 :authentication->set-provider
 (fn [db [_ provider]]
   (let [scopes (get-in db [:authentication :data :config :custom-scopes])
         auto-seeded? (get-in db [:authentication :data :config :custom-scopes-auto-seeded?])]
     (cond-> (assoc-in db [:authentication :data :selected-provider] provider)
       (and (= provider "pingfederate") (empty? scopes))
       (-> (assoc-in [:authentication :data :config :custom-scopes] ["groups"])
           (assoc-in [:authentication :data :config :custom-scopes-auto-seeded?] true))

       (and (not= provider "pingfederate") auto-seeded? (= scopes ["groups"]))
       (-> (assoc-in [:authentication :data :config :custom-scopes] [])
           (assoc-in [:authentication :data :config :custom-scopes-auto-seeded?] false))))))
;; Update authentication protocol (oidc or saml)
(rf/reg-event-db
 :authentication->set-protocol
 (fn [db [_ protocol]]
   (assoc-in db [:authentication :data :protocol] protocol)))

;; Update SAML configuration field
(rf/reg-event-db
 :authentication->update-saml-config-field
 (fn [db [_ field value]]
   (assoc-in db [:authentication :data :saml-config field] value)))

;; Update provider configuration field
(rf/reg-event-db
 :authentication->update-config-field
 (fn [db [_ field value]]
   (cond-> (assoc-in db [:authentication :data :config field] value)
     (= field :custom-scopes)
     (assoc-in [:authentication :data :config :custom-scopes-auto-seeded?] false))))

;; Choose how the OIDC client authenticates: "secret" or "federated-token"
(rf/reg-event-db
 :authentication->set-client-auth
 (fn [db [_ client-auth]]
   (cond-> (assoc-in db [:authentication :data :config :client-auth] client-auth)
     (and (= client-auth "federated-token")
          (cs/blank? (get-in db [:authentication :data :config :client-assertion-file])))
     (assoc-in [:authentication :data :config :client-assertion-file] "/var/run/secrets/hoop/idp/token"))))

;; Update advanced configuration field
(rf/reg-event-db
 :authentication->update-advanced-field
 (fn [db [_ field value]]
   (assoc-in db [:authentication :data :advanced field] value)))

;; Toggle local authentication
(rf/reg-event-db
 :authentication->toggle-local-auth
 (fn [db [_ enabled?]]
   (assoc-in db [:authentication :data :advanced :local-auth-enabled] enabled?)))

;; Generate new API key
(rf/reg-event-fx
 :authentication->generate-api-key
 (fn [{:keys [db]} _]
   {:fx [[:dispatch [:fetch {:method "POST"
                             :uri "/serverconfig/auth/apikey"
                             :on-success #(rf/dispatch [:authentication->generate-api-key-success %])
                             :on-failure #(rf/dispatch [:authentication->generate-api-key-failure %])}]]]}))

(rf/reg-event-fx
 :authentication->generate-api-key-success
 (fn [{:keys [db]} [_ response]]
   {:db (assoc-in db [:authentication :data :advanced :api-key]
                  {:secret (:rollout_api_key response)
                   :newly-generated? true})
    :fx [[:dispatch [:show-snackbar {:level :success
                                     :text "New API key generated successfully!"}]]]}))

(rf/reg-event-fx
 :authentication->generate-api-key-failure
 (fn [{:keys [db]} [_ error]]
   {:fx [[:dispatch [:show-snackbar {:level :error
                                     :text "Failed to generate new API key"
                                     :details error}]]]}))

;; Save authentication configuration
(rf/reg-event-fx
 :authentication->save-config
 (fn [{:keys [db]} _]
   (let [ui-config (get-in db [:authentication :data])
         newly-generated? (get-in ui-config [:advanced :api-key :newly-generated?])
         ;; Map UI structure back to API format
         is-idp? (= (:auth-method ui-config) "identity-provider")
         protocol (or (:protocol ui-config) "oidc")
         base-payload {:auth_method (if is-idp? protocol "local")
                       :admin_role_name (get-in ui-config [:advanced :admin-role])
                       :auditor_role_name (get-in ui-config [:advanced :auditor-role])
                       :webapp_users_management_status (if (get-in ui-config [:advanced :local-auth-enabled]) "active" "inactive")
                       :provider_name (get-in ui-config [:selected-provider])
                       :oidc_config (when (and is-idp? (= protocol "oidc"))
                                      (merge
                                       (if (= (get-in ui-config [:config :client-auth]) "federated-token")
                                         {:client_assertion_file (get-in ui-config [:config :client-assertion-file])}
                                         {:client_secret (get-in ui-config [:config :client-secret])})
                                       {:client_id (get-in ui-config [:config :client-id])
                                        :audience (get-in ui-config [:config :audience])
                                        :groups_claim (or (get-in ui-config [:config :groups-claim]) "groups")
                                        :issuer_url (get-in ui-config [:config :issuer-url])
                                        :scopes (or (get-in ui-config [:config :custom-scopes]) ["openid" "email" "profile"])}))
                       :saml_config (when (and is-idp? (= protocol "saml"))
                                      {:idp_metadata_url (get-in ui-config [:saml-config :idp-metadata-url])
                                       :groups_claim (or (get-in ui-config [:saml-config :groups-claim]) "groups")})}
         ;; Only include rollout_api_key if a new one was generated
         api-payload (if newly-generated?
                       (assoc base-payload :rollout_api_key (get-in ui-config [:advanced :api-key :secret]))
                       base-payload)]
     {:db (assoc-in db [:authentication :submitting?] true)
      :fx [[:dispatch [:fetch {:method "PUT"
                               :uri "/serverconfig/auth"
                               :body api-payload
                               :on-success #(rf/dispatch [:authentication->save-config-success %])
                               :on-failure #(rf/dispatch [:authentication->save-config-failure %])}]]]})))

(rf/reg-event-fx
 :authentication->save-config-success
 (fn [{:keys [db]} [_ response]]
   {:db (assoc-in db [:authentication :submitting?] false)
    :fx [[:dispatch [:show-snackbar {:level :success
                                     :text "Authentication configuration saved successfully!"}]]
         ;; Refresh configuration to ensure UI is in sync
         [:dispatch [:authentication->get-config]]]}))

(rf/reg-event-fx
 :authentication->save-config-failure
 (fn [{:keys [db]} [_ error]]
   {:db (assoc-in db [:authentication :submitting?] false)
    :fx [[:dispatch [:show-snackbar {:level :error
                                     :text "Failed to save authentication configuration"
                                     :details error}]]]}))

