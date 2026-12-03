import type { StreamParser } from "@codemirror/language";
import { nginx as base } from "@codemirror/legacy-modes/mode/nginx";

type State = { tokenize: unknown };

const parser = base as StreamParser<State>;
const code = parser.startState!(2).tokenize;
const path = /^(?![$\d])[^\s;{}'"#]*\/[^\s;{}'"#]*/;

export const nginx: StreamParser<State> = {
  ...parser,
  token(stream, state) {
    if (state.tokenize === code && stream.match(path)) return null;
    return parser.token(stream, state);
  },
};
