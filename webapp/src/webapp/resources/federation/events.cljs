(ns webapp.resources.federation.events
  (:require
   [clojure.string :as str]
   [re-frame.core :as rf]))

;; gcp_oauth per-user consent flow. Each user connects their own Google
;; account to a connection: the gateway returns a Google consent URL, the
;; browser is sent there, and Google redirects back to the gateway callback
;; (which stores the refresh token) and then back to this page with a
;; ?federation_oauth=success|error outcome that :federation/handle-oauth-outcome
;; turns into a snackbar.
(rf/reg-event-fx
 :federation/oauth-connect
 (fn [_ [_ connection-name]]
   (let [redirect (.. js/window -location -href)]
     {:fx [[:dispatch [:fetch {:method "GET"
                               :uri (str "/connections/" connection-name "/federation/oauth/authorize")
                               :query-params {:redirect redirect}
                               :on-success (fn [response]
                                             (when-let [authorize-url (:url response)]
                                               (set! js/window.location.href authorize-url)))
                               :on-failure (fn [error]
                                             (rf/dispatch [:show-snackbar {:level :error
                                                                           :text "Failed to start Google authorization"
                                                                           :details error}]))}]]]})))

;; Per-user OAuth connection status, keyed by connection name. Lets end-user
;; surfaces (the webclient) know whether the signed-in user has connected their
;; Google account to a gcp_oauth connection so they can be prompted before
;; running. The status endpoint is access-scoped and gcp_oauth-gated on the
;; backend; for non-federated or non-oauth connections it returns provider="".
(rf/reg-event-fx
 :federation/oauth-status
 (fn [_ [_ connection-name]]
   (when-not (str/blank? connection-name)
     {:fx [[:dispatch [:fetch {:method "GET"
                               :uri (str "/connections/" connection-name "/federation/oauth")
                               :on-success (fn [response]
                                             (rf/dispatch [:federation/set-oauth-status connection-name response]))
                               ;; A 404 means the connection isn't visible/federated for
                               ;; this user; treat it as "nothing to connect".
                               :on-failure (fn [_]
                                             (rf/dispatch [:federation/set-oauth-status connection-name nil]))}]]]})))

(rf/reg-event-db
 :federation/set-oauth-status
 (fn [db [_ connection-name status]]
   (assoc-in db [:resources/federation :oauth-status connection-name]
             {:provider (:provider status)
              :connected (boolean (:connected status))
              :google_email (:google_email status)})))

;; Reads the ?federation_oauth=success|error&reason=... the OAuth callback
;; appends when redirecting the browser back to the app. Shows the outcome as a
;; snackbar, refreshes the connection's status (so a freshly-connected account
;; clears any "connect" prompt), then strips the params so a refresh doesn't
;; replay the toast. Safe to dispatch on any page mount: it is a no-op when the
;; params are absent.
(rf/reg-event-fx
 :federation/consume-oauth-return
 (fn [_ _]
   (let [params (js/URLSearchParams. (.. js/window -location -search))
         outcome (.get params "federation_oauth")]
     (if (str/blank? outcome)
       {}
       (let [reason (.get params "reason")
             role (.get params "role")
             url (js/URL. (.. js/window -location -href))]
         (.delete (.-searchParams url) "federation_oauth")
         (.delete (.-searchParams url) "reason")
         (.replaceState js/history nil "" (.toString url))
         {:fx (cond-> [[:dispatch [:federation/handle-oauth-outcome outcome reason]]]
                (and (= outcome "success") (not (str/blank? role)))
                (conj [:dispatch [:federation/oauth-status role]]))})))))

(rf/reg-event-fx
 :federation/handle-oauth-outcome
 (fn [_ [_ outcome reason]]
   {:fx [[:dispatch
          (case outcome
            "success" [:show-snackbar {:level :success
                                       :text "Google account connected"}]
            "error" [:show-snackbar {:level :error
                                     :text (str "Google authorization failed"
                                                (when-not (str/blank? reason)
                                                  (str ": " (str/replace reason "_" " "))))}]
            [:show-snackbar {:level :info :text "Google authorization finished"}])]]}))
