(ns webapp.resources.subs
  (:require
   [re-frame.core :as rf]))

;; Resource roles
(rf/reg-sub
 :resources->resource-roles
 (fn [db [_ resource-id]]
   (get-in db [:resources->resource-roles resource-id])))
