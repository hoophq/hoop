(ns webapp.shared-ui.sidebar.constants
  (:require
   ["@radix-ui/themes" :refer [Badge Flex Text]]
   ["lucide-react" :refer [BookMarked Boxes GalleryVerticalEnd
                           PackageSearch Package Search
                           ShieldCheck SquareCode VenetianMask BookUp2
                           Sparkles KeyRound]]
   [re-frame.core :as rf]
   [webapp.routes :as routes]))

(def agents-flag "experimental.agents")

(def icons-registry
  {"Resources" (fn [& [{:keys [size] :or {size 24}}]]
                 [:> Package {:size size}])
   "Terminal" (fn [& [{:keys [size] :or {size 24}}]]
                [:> SquareCode {:size size}])
   "Runbooks" (fn [& [{:keys [size] :or {size 24}}]]
                [:> BookUp2 {:size size}])
   "Sessions" (fn [& [{:keys [size] :or {size 24}}]]
                [:> GalleryVerticalEnd {:size size}])
   "RunbooksSetup" (fn [& [{:keys [size] :or {size 24}}]]
                     [:> BookMarked {:size size}])
   "Guardrails" (fn [& [{:keys [size] :or {size 24}}]]
                  [:> ShieldCheck {:size size}])
   "AIDataMasking" (fn [& [{:keys [size] :or {size 24}}]]
                     [:> VenetianMask {:size size}])
   "AISessionAnalyzer" (fn [& [{:keys [size] :or {size 24}}]]
                         [:> Sparkles {:size size}])
   "MachineIdentities" (fn [& [{:keys [size] :or {size 24}}]]
                         [:> KeyRound {:size size}])
   "ResourceDiscovery" (fn [& [{:keys [size] :or {size 24}}]]
                         [:> PackageSearch {:size size}])
   "authentication" (fn [& [{:keys [size] :or {size 24}}]]
                      [:> ShieldCheck {:size size}])
   "Search" (fn [& [{:keys [size] :or {size 24}}]]
              [:> Search {:size size}])
   "Provisioning" (fn [& [{:keys [size] :or {size 24}}]]
                    [:> Boxes {:size size}])})

;; Menu principal
(def main-routes
  [{:name "Resources"
    :label "Resources"
    :icon (get icons-registry "Resources")
    :uri (routes/url-for :resources)
    :navigate :resources
    :admin-only? false
    :feature-flag agents-flag}
   {:name "Terminal"
    :label "Terminal"
    :icon (get icons-registry "Terminal")
    :uri (routes/url-for :editor-plugin)
    :navigate :editor-plugin
    :admin-only? false
    :feature-flag agents-flag}
   {:name "Runbooks"
    :label "Runbooks"
    :icon (get icons-registry "Runbooks")
    :uri (routes/url-for :runbooks)
    :navigate :runbooks
    :admin-only? false
    :license-feature "runbooks"
    :feature-flag agents-flag}
   {:name "Sessions"
    :label "Sessions"
    :icon (get icons-registry "Sessions")
    :uri (routes/url-for :sessions)
    :navigate :sessions
    :admin-only? false}
   {:name "Provisioning"
    :label "Provisioning"
    :icon (get icons-registry "Provisioning")
    :uri (routes/url-for :provisioning)
    :navigate :provisioning
    :admin-only? true
    :license-feature "provisioning-hub"
    :feature-flag agents-flag}
   {:name "Search"
    :label "Search"
    :icon (get icons-registry "Search")
    :action #(rf/dispatch [:command-palette->open])
    :admin-only? false
    :badge (fn []
             [:> Flex {:gap "3"}
              [:> Text {:weight "regular"} "cmd + K"]
              [:> Badge {:variant "solid" :color "green"}
               "NEW"]])}])

;; Seção Discover
(def discover-routes
  [{:name "RunbooksSetup"
    :label "Runbooks Setup"
    :icon (get icons-registry "RunbooksSetup")
    :uri (routes/url-for :runbooks-setup)
    :navigate :runbooks-setup
    :admin-only? true
    :license-feature "runbooks"
    :feature-flag agents-flag}
   {:name "Guardrails"
    :label "Guardrails"
    :icon (get icons-registry "Guardrails")
    :uri (routes/url-for :guardrails)
    :navigate :guardrails
    :admin-only? true
    :license-feature "guardrails"}
   {:name "AISessionAnalyzer"
    :label "AI Session Analyzer"
    :icon (get icons-registry "AISessionAnalyzer")
    :uri (routes/url-for :ai-session-analyzer)
    :navigate :ai-session-analyzer
    :admin-only? true
    :license-feature "ai-session-analyzer"}
   {:name "AIDataMasking"
    :label "Live Data Masking"
    :icon (get icons-registry "AIDataMasking")
    :uri (routes/url-for :ai-data-masking)
    :navigate :ai-data-masking
    :admin-only? true
    :license-feature "data-masking"}
   {:name "ResourceDiscovery"
    :label "Resource Discovery"
    :icon (get icons-registry "ResourceDiscovery")
    :uri (routes/url-for :integrations-aws-connect)
    :navigate :integrations-aws-connect
    :admin-only? true
    :license-feature "resource-discovery"
    :feature-flag agents-flag
    :badge "BETA"}
   {:name "MachineIdentities"
    :label "Machine Identities"
    :icon (get icons-registry "MachineIdentities")
    :uri (routes/url-for :machine-identities)
    :navigate :machine-identities
    :admin-only? true
    :license-feature "machine-identities"
    :feature-flag agents-flag}])

;; Integrations
(def integrations-management
  [{:name "authentication"
    :label "Authentication"
    :uri (routes/url-for :integrations-authentication)
    :navigate :integrations-authentication
    :admin-only? true
    :selfhosted-only? true}])
