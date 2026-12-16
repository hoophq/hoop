(ns webapp.features.activation-journey.events
  (:require
   [re-frame.core :as rf]))

;; State path: [:activation-journey]
;;
;; Shape:
;; {:masking-rules {:status :idle|:loading|:success|:error :data [...]}
;;  :terminal-banner-index      <int>
;;  :terminal-banner-dismissed? <bool>}

(defn- admin? [db]
  (boolean (get-in db [:users->current-user :data :admin?])))

;; Idempotent bootstrap dispatched by every activation-journey surface on
;; mount. All backing endpoints are admin-only, so this is a no-op for
;; non-admin users (their surfaces render nothing).
(rf/reg-event-fx
 :activation-journey/init
 (fn [{:keys [db]} _]
   (if-not (admin? db)
     {}
     {:db (assoc-in db [:activation-journey :requested?] true)
      :fx [[:dispatch [:guardrails->get-all]]
           [:dispatch [:ai-session-analyzer/get-rules]]
           [:dispatch [:ai-session-analyzer/get-provider]]
           [:dispatch [:activation-journey/fetch-masking-rules]]
           [:dispatch [:gateway->get-info]]]})))

;; Rotates the post-execution terminal banner through the feature templates.
;; The index lives in app-db on purpose: it advances once per execution and
;; resets on page load — persisting it across sessions adds state with no
;; UX payoff (the spec only asks that banners cycle in sequence).
(rf/reg-event-db
 :activation-journey/advance-terminal-banner
 (fn [db _]
   (update-in db [:activation-journey :terminal-banner-index] (fnil inc 0))))

(rf/reg-event-db
 :activation-journey/dismiss-terminal-banner
 (fn [db _]
   (.setItem (.-localStorage js/window) "activation-journey-terminal-banner-seen" "true")
   (assoc-in db [:activation-journey :terminal-banner-dismissed?] true)))

(rf/reg-event-fx
 :activation-journey/fetch-masking-rules
 (fn [{:keys [db]} _]
   {:db (assoc-in db [:activation-journey :masking-rules :status] :loading)
    :fx [[:dispatch
          [:fetch {:method "GET"
                   :uri "/datamasking-rules"
                   :on-success #(rf/dispatch [:activation-journey/set-masking-rules %])
                   :on-failure #(rf/dispatch [:activation-journey/set-masking-rules-failure %])}]]]}))

(rf/reg-event-db
 :activation-journey/set-masking-rules
 (fn [db [_ rules]]
   (assoc-in db [:activation-journey :masking-rules]
             {:status :success :data (vec (or rules []))})))

;; Promotional surfaces degrade silently on fetch failure — cards and banners
;; simply treat the feature as not configured instead of toasting an error.
(rf/reg-event-db
 :activation-journey/set-masking-rules-failure
 (fn [db [_ error]]
   (assoc-in db [:activation-journey :masking-rules]
             {:status :error :data [] :error error})))

;; No feature needs a seed event any more: every create form is a React page
;; and seeds itself from ?template=&connections=.
