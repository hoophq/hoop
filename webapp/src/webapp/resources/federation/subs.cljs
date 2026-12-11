(ns webapp.resources.federation.subs
  (:require
   [re-frame.core :as rf]))

(rf/reg-sub
 :federation/oauth-status
 (fn [db [_ connection-name]]
   (get-in db [:resources/federation :oauth-status connection-name])))
