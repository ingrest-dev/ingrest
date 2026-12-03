import { Fragment, type ElementType, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

type Props = {
  keypath: string;
  values: Record<string, ReactNode>;
  tag?: ElementType;
  className?: string;
  count?: number;
};

export default function I18nT({ keypath, values, tag: Tag = Fragment, className, count }: Props) {
  const { t } = useTranslation();
  const marks = Object.fromEntries(Object.keys(values).map((k) => [k, `{{${k}}}`]));
  const text = String(
    t(keypath as never, { ...marks, count, interpolation: { escapeValue: false } } as never),
  );
  const parts = text.split(/(\{\{\w+\}\})/g).map((part, i) => {
    const m = part.match(/^\{\{(\w+)\}\}$/);
    return <Fragment key={i}>{m ? (values[m[1]] ?? part) : part}</Fragment>;
  });
  return Tag === Fragment ? <>{parts}</> : <Tag className={className}>{parts}</Tag>;
}
