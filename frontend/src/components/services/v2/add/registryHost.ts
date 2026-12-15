export const PUBLIC_IMAGE = 'public';

// The registry an image comes from; a bare name lives on Docker Hub.
export function imageRegistry(image: string): string {
  if (!image) return '';
  const first = image.split('/')[0];
  const hasHost = image.includes('/') && (first.includes('.') || first.includes(':') || first === 'localhost');
  return hasHost ? first : 'docker.io';
}

// A saved login only helps an image on its own registry.
export function loginProblem(choice: string, image: string): string | undefined {
  if (choice === PUBLIC_IMAGE) return undefined;
  const host = imageRegistry(image);
  return host && host !== choice ? `This login is for ${choice}, but the image is on ${host}.` : undefined;
}
