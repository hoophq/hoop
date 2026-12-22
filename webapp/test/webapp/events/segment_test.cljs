(ns webapp.events.segment-test
  (:require
   ["@segment/analytics-next" :refer [AnalyticsBrowser]]
   [cljs.test :refer-macros [deftest is use-fixtures]]
   [re-frame.core :as rf]
   [re-frame.db :as rf-db]
   [webapp.events.segment]))

(defonce ^:private real-load (.-load AnalyticsBrowser))
(defonce ^:private load-calls (atom []))

(use-fixtures :each
  {:before (fn []
             (reset! load-calls [])
             (set! (.-load AnalyticsBrowser)
                   (fn [& args] (swap! load-calls conj args) #js{})))
   :after (fn [] (set! (.-load AnalyticsBrowser) real-load))})

(deftest segment-load-skips-the-intercom-destination
  (reset! rf-db/app-db {:gateway->info {:data {:analytics_tracking "enabled"}}})
  (rf/dispatch-sync [:segment->load])
  (is (= 1 (count @load-calls)))
  (let [^js options (second (first @load-calls))]
    (is (false? (some-> options .-integrations .-Intercom)))))
