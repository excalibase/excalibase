// Our icon and name, the one place that draws them. It renders the two side by side; the parent lays them out.
// The picture is a 96px copy of public/logo-icon.png, which stays for those who link to it.
export function Brand({ name = 'Excalibase', nameClassName }: { readonly name?: string; readonly nameClassName?: string }) {
  return (
    <>
      <img src="/logo-icon-96.png" alt="" width={24} height={24} className="h-6 w-6 object-contain" />
      <span className={nameClassName}>{name}</span>
    </>
  );
}
