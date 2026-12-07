package com.coffeely.mobile.push

import com.google.firebase.messaging.FirebaseMessagingService
import com.google.firebase.messaging.RemoteMessage

/**
 * Приём push от FCM. В фоне уведомление рисует система по notification-полю,
 * и этот сервис не запускается; на переднем плане сообщение приходит сюда.
 */
class CoffeelyMessagingService : FirebaseMessagingService() {
    override fun onNewToken(token: String) {
        PushAndroid.onNewToken(token)
    }

    override fun onMessageReceived(message: RemoteMessage) {
        PushAndroid.onMessage(message)
    }
}
