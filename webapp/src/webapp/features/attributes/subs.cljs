(ns webapp.features.attributes.subs
  (:require
   [re-frame.core :as rf]))

(rf/reg-sub
 :attributes/list
 (fn [db]
   (get-in db [:attributes :list])))

(rf/reg-sub
 :attributes/list-data
 :<- [:attributes/list]
 (fn [list]
   (or (:data list) [])))
