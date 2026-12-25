// kit-ui ships the shared matching examples with its tests but does not export them.
import examples from "../../node_modules/@kenn-io/kit-ui/tests/unit/textmatch-examples.json";

const forms = (value: string) => [...new Set([value.normalize("NFC"), value.normalize("NFD")])];

/** Each shared matching example with the query and the text each composed and decomposed. */
export const textMatchExamples = examples.flatMap(({ query, text, match }) =>
  forms(query).flatMap((q) => forms(text).map((t) => ({ query: q, text: t, match }))),
);
