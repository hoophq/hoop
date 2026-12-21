(ns webapp.features.attributes.events
  (:require
   [re-frame.core :as rf]))

(rf/reg-event-fx
 :attributes/list
 (fn [{:keys [db]} _]
   {:db (assoc-in db [:attributes :list :status] :loading)
    :fx [[:dispatch [:fetch {:method "GET"
                             :uri "/attributes"
                             :on-success #(rf/dispatch [:attributes/list-success %])
                             :on-failure #(rf/dispatch [:attributes/list-failure %])}]]]}))

(rf/reg-event-db
 :attributes/list-success
 (fn [db [_ response]]
   (update-in db [:attributes :list] merge {:status :success :data (or (:data response) [])})))

(rf/reg-event-fx
 :attributes/list-failure
 (fn [{:keys [db]} [_ error]]
   {:db (update-in db [:attributes :list] merge {:status :error :error error})
    :fx [[:dispatch [:show-snackbar {:level :error
                                     :text "Failed to load attributes"
                                     :details error}]]]}))

(rf/reg-event-fx
 :attributes/create-inline
 (fn [{:keys [db]} [_ attr-data]]
   {:db (assoc-in db [:attributes :submitting?] true)
    :fx [[:dispatch [:fetch {:method "POST"
                             :uri "/attributes"
                             :body attr-data
                             :on-success #(rf/dispatch [:attributes/create-inline-success attr-data])
                             :on-failure #(rf/dispatch [:attributes/create-failure %])}]]]}))

(rf/reg-event-fx
 :attributes/create-inline-success
 (fn [{:keys [db]} [_ attr-data]]
   {:db (assoc-in db [:attributes :submitting?] false)
    :fx [[:dispatch [:attributes/list]]
         [:dispatch [:show-snackbar {:level :success
                                     :text (str "Attribute '" (:name attr-data) "' created successfully!")}]]]}))

(rf/reg-event-fx
 :attributes/create-failure
 (fn [{:keys [db]} [_ error]]
   {:db (assoc-in db [:attributes :submitting?] false)
    :fx [[:dispatch [:show-snackbar {:level :error
                                     :text "Failed to create attribute"
                                     :details error}]]]}))
