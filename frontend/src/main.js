import { createApp } from 'vue'
import { createPinia } from 'pinia'
import './theme/fonts'
import App from './App.vue'
import './style.css'
import './theme/theme-transition.css'

const app = createApp(App)
app.use(createPinia())
app.mount('#app')
