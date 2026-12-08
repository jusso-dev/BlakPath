import '../css/app.css';
import { createInertiaApp, router } from '@inertiajs/react';

void createInertiaApp({
    title: (title) => (title ? `${title} - BlakPath` : 'BlakPath'),
    progress: {
        color: '#8f4718',
    },
});

if (import.meta.env.DEV && typeof document !== 'undefined') {
    document.addEventListener('laravel:restarted', (event) => {
        event.preventDefault();
        router.reload();
    });
}
