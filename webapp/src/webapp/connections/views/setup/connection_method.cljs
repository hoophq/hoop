(ns webapp.connections.views.setup.connection-method
  (:require
   [clojure.string :as cs]))

(defn prefix-to-source
  "Convert a prefix string to its corresponding source string."
  [prefix]
  (cond
    (= prefix "_vaultkv1:") "vault-kv1"
    (= prefix "_vaultkv2:") "vault-kv2"
    (= prefix "_aws:") "aws-secrets-manager"
    (= prefix "_aws_iam_rds:") "aws-iam-role"
    :else nil))

(defn normalize-credential-value
  "Normalize credentials into {:value :source}"
  [value]
  (cond
    (map? value)
    (let [raw-value (if (contains? value :value) (:value value) value)
          source (or (:source value)
                     (when-let [prefix (:prefix value)]
                       (prefix-to-source prefix))
                     "manual-input")]
      {:value (str raw-value)
       :source source})

    (string? value)
    (let [prefixes ["_aws_iam_rds:" "_vaultkv1:" "_vaultkv2:" "_aws:"]
          matched-prefix (some (fn [prefix]
                                 (when (cs/starts-with? value prefix)
                                   prefix))
                               prefixes)
          stripped-value (if matched-prefix
                           (subs value (count matched-prefix))
                           value)
          source (or (prefix-to-source matched-prefix)
                     "manual-input")]
      {:value stripped-value
       :source source})

    :else {:value (str value)
           :source "manual-input"}))
