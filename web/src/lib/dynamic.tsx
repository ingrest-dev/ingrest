import type { ComponentProps, ElementType } from "react";

type Props<T extends ElementType> = { is: T | undefined } & ComponentProps<T>;

export function Dynamic<T extends ElementType>({ is: Component, ...props }: Props<T>) {
  if (!Component) return null;
  return <Component {...props} />;
}
