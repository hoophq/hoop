(ns webapp.headless-test-runner
  "Runner of the `:headless-test` build. Runs every test namespace and puts
  the counts in `window.hoopTestResult` for scripts/run-headless-tests.mjs."
  ;; env/get-test-data is a macro: recompile this ns on every build.
  {:dev/always true}
  (:require
   [cljs.test :as ct]
   [shadow.test :as st]
   [shadow.test.env :as env]))

(defmethod ct/report [::ct/default :end-run-tests] [m]
  (set! (.-hoopTestResult js/window)
        (clj->js (select-keys m [:test :pass :fail :error]))))

(defn start []
  (env/reset-test-data! (env/get-test-data))
  (st/run-all-tests (ct/empty-env) nil))

(defn stop [done]
  (done))

(defn ^:export init []
  (enable-console-print!)
  (start))
