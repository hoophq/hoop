(ns webapp.events.auth
  (:require
   [re-frame.core :as rf]
   [webapp.routes :as routes]))

(rf/reg-event-fx
 :auth->logout
 (fn [{:keys [db]} []]
   (let [auth0-logout-url (str "https://hoophq.us.auth0.com"
                               "/v2/logout?"
                               "client_id=DatIOCxntNv8AZrQLVnLb3tr1Y3oVwGW"
                               "&returnTo=" (js/encodeURIComponent
                                             (str (. (. js/window -location) -origin)
                                                  (routes/url-for :login-hoop)))
                               "&federated")

         auth-method (get-in db [:gateway->info :data :auth_method])
         multitenant? (= (get-in db [:users->current-user :data :tenancy_type]) "multitenant")]

     (if (and multitenant? (not= auth-method "saml"))
       (do
         (set! (.. js/window -location -href) auth0-logout-url)
         {:db {}})

       {:fx [[:dispatch [:navigate :logout-hoop]]]}))))
