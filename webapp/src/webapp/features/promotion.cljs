(ns webapp.features.promotion
  (:require
   ["@radix-ui/themes" :refer [Avatar Box Button Flex Heading Text]]
   [re-frame.core :as rf]
   [reagent.core :as r]
   [webapp.components.callout-link :as callout-link]
   [webapp.config :as config]))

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

;; Drawn like FeaturePromotion in webapp_v2 (hoop-ui skill): square indigo
;; icon tiles, a pill primary button, a pill docs link.
(defn feature-item
  "Component to display a feature item with an icon"
  [{:keys [icon title description]}]
  [:> Flex {:align "start" :gap "5"}
   [:> Avatar {:size "4"
               :radius "none"
               :variant "soft"
               :color "indigo"
               :aria-hidden true
               :fallback  (r/as-element
                           icon)}]
   [:> Flex {:direction "column" :gap "1"}
    [:> Heading {:size "5" :weight "bold" :class "text-gray-12"}
     title]
    [:> Text {:size "3" :class "text-gray-12"}
     description]]])

(defn feature-promotion
  "Generic component to display feature state:
   - Empty state: when the feature is available but has no content
   - Upgrade plan: when the feature requires a plan upgrade

   Parameters:
   feature-name      - Name of the feature (Access Control, Guardrails, etc.)
   mode              - :empty-state or :upgrade-plan
   image             - Optional path under /images/illustrations/; omit for a placeholder panel
   description       - Short description of the feature
   feature-items     - List of items with feature details (title, description, icon)
   on-primary-click  - Function for the primary button click
   primary-text      - Text for the primary button (optional, default is based on mode)"
  [{:keys [feature-name
           mode
           image
           description
           feature-items
           on-primary-click
           primary-text
           extra-information
           link-button-href
           link-button-text]}]
  (let [is-empty-state? (= mode :empty-state)
        button-text (or primary-text
                        (if is-empty-state?
                          (str "Create new " feature-name)
                          "Request demo"))]
    [:> Box {:class "flex h-full overflow-hidden"}
     ;; my-auto centers only while the content fits; justify-center clipped the
     ;; primary button out of reach on a short window.
     [:> Box {:class "w-1/2 p-12 flex flex-col overflow-y-auto"}
      [:> Box {:class "my-auto space-y-radix-8"}
       [:> Box {:class "space-y-radix-2"}
        [:> Heading {:as "h1" :size "8" :weight "bold" :class "text-gray-12"}
         (str "Get more with " feature-name)]

        [:> Text {:as "p" :size "5" :class "text-gray-11"}
         description]]

       [:> Box {:class "space-y-radix-6"}
        (for [item feature-items]
          ^{:key (:title item)}
          [feature-item item])]

       (when extra-information
         [:> Text {:size "2" :class "text-gray-11"}
          extra-information])

       (when (and link-button-href link-button-text)
         [callout-link/main {:href (get-in config/docs-url link-button-href)
                             :text link-button-text}])

       (when (and on-primary-click button-text)
         [:> Button {:size "3"
                     :radius "full"
                     :onClick on-primary-click
                     :class "self-start"}
          button-text])]]

     [:> Box {:class "w-1/2 min-h-full flex-shrink-0"
              :style {:background-color "var(--indigo-3)"}}
      (if image
        [:img {:src (str "/images/illustrations/" image)
               :alt (str feature-name " illustration")
               :class "w-full h-full object-cover"}]
        [:> Box {:class "w-full h-full min-h-[28rem]"}])]]))

