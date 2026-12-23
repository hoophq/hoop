(ns webapp.events.segment
  (:require
   ["@segment/analytics-next" :refer [AnalyticsBrowser]]
   [re-frame.core :as rf]
   [webapp.config :as config]))

(rf/reg-event-fx
 :segment->load
 (fn [{:keys [db]} [_ event-callback]]
   (let [analytics-tracking (= "enabled" (get-in db [:gateway->info :data :analytics_tracking] "disabled"))]
     (if (not analytics-tracking)
       ;; If analytics tracking is disabled, don't load segment
       {}
       ;; Otherwise, load segment
       ;; Segment's Intercom destination boots the messenger without user_hash,
       ;; and Intercom's Messenger Security rejects it. :initialize-intercom owns it.
       (let [segment-analytics (.load AnalyticsBrowser
                                      #js{:writeKey config/segment-write-key}
                                      #js{:integrations #js{:Intercom false}})]
         (merge
          {:db (assoc db :segment->analytics segment-analytics)}
          (when event-callback
            {:fx [[:dispatch event-callback]]})))))))

(rf/reg-event-fx
 :segment->track
 (fn [{:keys [db]} [_ event-name properties]]
   (let [analytics-tracking (= "enabled" (get-in db [:gateway->info :data :analytics_tracking] "disabled"))]
     (if (not analytics-tracking)
       ;; If analytics tracking is disabled, don't send track events
       {}
       ;; Otherwise, send track events
       (let [analytics (-> db :segment->analytics)]
         (if (nil? analytics)
           {:fx [[:dispatch [:segment->load [:segment->track event-name properties]]]]}
           (do
             (.track analytics event-name (clj->js (merge
                                                    {:hostname (.-hostname js/location)}
                                                    properties)))
             {})))))))
