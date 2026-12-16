import { createContext, useContext } from 'react';

// True inside the console layout's auth card (studio_v2): the auth pages draw the canvas look there and the first one elsewhere.
const AuthLook = createContext(false);

export const AuthLookProvider = AuthLook.Provider;
export const useAuthV2 = () => useContext(AuthLook);
