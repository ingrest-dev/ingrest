import RootlessPorts from "@/components/containers/RootlessPorts";
import RootlessUsers from "@/components/containers/RootlessUsers";

type Props = Record<string, never>;
export default function RootlessSettings(_props: Props) {
  return (
    <>
      <RootlessUsers />
      <RootlessPorts />
    </>
  );
}
