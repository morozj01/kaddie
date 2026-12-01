# test/corpus

Planted-secret and prompt-injection corpora for the redaction and
adversarial tests (T3.1, T3.2, T6.10).

Redaction fixtures hold no realistic credential: a secret is a template
`{{charset:n}}` (`alnum`, `hex`, `b64`, `b64url`, `upper`, `upperdigits`,
`digits` or `lower`) that the tests expand to `n` random characters from a RNG
seeded by the file name, and every expanded span must not survive.
`secrets/<class>.txt` and `nonsecrets/*.txt` hold entries separated by blank
lines (`#` lines are comments): each secrets entry must leave no planted span
and a tag of the file's class, each nonsecrets entry must come back unchanged.
`objects/<name>.yaml` is one object per profile kind with templates in its
secret positions, and `# keep: a.b[0].c` header lines (`["k.with/dots"]` for
such a key) name fields that must come back unchanged; `objects/*.crd.yaml`
are the CustomResourceDefinitions served for the custom resource fixtures.
