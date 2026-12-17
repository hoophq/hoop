(ns webapp.features.promotion
  (:require
   [re-frame.core :as rf]))

;; DES-259: no page shows a feature promotion any more; each feature opens on
;; its own empty state. request-demo still serves the activation journey.

(defn request-demo
  []
  (let [analytics-tracking @(rf/subscribe [:gateway->analytics-tracking])
        user (:data @(rf/subscribe [:users->current-user]))]
    (if analytics-tracking
      (do
        ;; Self-heal the messenger before opening it. The app-boot
        ;; :initialize-intercom runs when the user loads and reads
        ;; analytics_tracking from gateway->info; when the user resolves
        ;; first it shuts Intercom down and skips the boot, leaving
        ;; showNewMessage with a blank (unbooted) messenger window.
        (when-not (.-Intercom js/window)
          (rf/dispatch-sync [:tracking->load-scripts]))
        (when (and (.-Intercom js/window)
                   (not (.-booted js/window.Intercom)))
          (rf/dispatch-sync [:initialize-intercom user]))
        (if (.-Intercom js/window)
          (js/window.Intercom "showNewMessage" "I want to upgrade my current plan")
          (.open js/window "https://hoop.dev/meet" "_blank")))
      (.open js/window "https://hoop.dev/meet" "_blank"))))
